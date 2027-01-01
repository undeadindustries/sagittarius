import assert from "node:assert/strict";
import test from "node:test";
import {
  addComposerChip,
  buildChipSubmission,
  buildDescSnippet,
  classifySlashBehavior,
  decodeComposerDraftText,
  encodeComposerDraftText,
  escapeAtMentionToken,
  extractLeadingSlashChain,
  extractSlashTrigger,
  iconKindForCommand,
  popupItemToChip,
  rankSlashPopupItems,
  reconcileSlashPopupSelection,
  removeComposerChip,
  shouldFallThroughToArgCompletion,
  slashSkillCatalogEqual,
  spliceSlashTrigger,
  splitChipSlots,
} from "../src/slash_chips_model.ts";

const SAMPLE_OPS = [
  { op: "plan", description: "Switch to plan mode (shortcut for /mode plan)" },
  { op: "ask", description: "Switch to ask mode (shortcut for /mode ask)" },
  { op: "debug", description: "Switch to debug mode (shortcut for /mode debug)" },
  { op: "agent", description: "Switch to agent mode (shortcut for /mode agent)" },
  { op: "team-lead", description: "Switch to Team Lead mode" },
  { op: "grill", description: "Socratic interrogation mode: interview to align on a plan", args: "[<topic>|status]" },
  { op: "goal", description: "Autonomous run-until-done mode", args: "[<objective>|status]" },
  { op: "btw", description: "Ask a read-only side question", args: "[<question>]" },
  { op: "clear", description: "Clear conversation history" },
  { op: "providers", description: "Configure AI providers" },
  { op: "chat rename", description: "Rename current session", args: "<name>" },
  { op: "chat resume", description: "Resume a previous session", args: "[<id>]" },
  { op: "theme", description: "Switch UI theme", args: "[<name>]" },
  { op: "proceed", description: "Execute pending plan", args: "[<path>]" },
  { op: "system-prompt", description: "Choose system prompt preset" },
  { op: "screen fullscreen", description: "Terminal fullscreen mode" },
];

const SAMPLE_SKILLS = [
  {
    name: "bug-review",
    description: "High-precision code, security, and plan-drift review for Antigravity and Sagittarius.",
  },
  {
    name: "golang",
    description: "Go systems, service, and desktop GUI engineering standards.",
  },
  {
    name: "fetch-helper",
    description: "Fetch remote metadata and metrics safely.",
  },
  {
    name: "disabled-skill",
    description: "Should never appear when disabled.",
    disabled: true,
  },
];

test("classifySlashBehavior separates chip commands from immediate ops", () => {
  assert.equal(classifySlashBehavior(SAMPLE_OPS[0]), "chip"); // plan
  assert.equal(classifySlashBehavior(SAMPLE_OPS[5]), "chip"); // grill
  assert.equal(classifySlashBehavior(SAMPLE_OPS[6]), "chip"); // goal
  assert.equal(classifySlashBehavior(SAMPLE_OPS[10]), "chip"); // chat rename <name>
  assert.equal(classifySlashBehavior(SAMPLE_OPS[8]), "immediate"); // clear
  assert.equal(classifySlashBehavior(SAMPLE_OPS[9]), "immediate"); // providers
  assert.equal(classifySlashBehavior(SAMPLE_OPS[13]), "chip"); // proceed [<path>]
  assert.equal(iconKindForCommand("proceed"), "plan");
});

test("rankSlashPopupItems searches commands and enabled skills with highlight offsets", () => {
  const items = rankSlashPopupItems("/plan", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 10);
  assert.ok(items.length >= 3);
  assert.equal(items[0]?.label, "plan");
  assert.equal(items[0]?.kind, "command");
  assert.equal(items[0]?.icon, "plan");
  assert.deepEqual(items[0]?.nameMatch, { start: 0, end: 4 });

  // grill and bug-review match "plan" inside their descriptions!
  const labels = items.map((i) => i.label);
  assert.ok(labels.includes("grill"), `expected grill in ${labels}`);
  assert.ok(labels.includes("bug-review"), `expected bug-review in ${labels}`);
  assert.ok(!labels.includes("disabled-skill"), "disabled skills must be excluded");

  const bugReview = items.find((i) => i.label === "bug-review");
  assert.equal(bugReview?.icon, "skill");
  assert.equal(bugReview?.behavior, "chip");
  assert.ok(bugReview?.descSnippet.matchRange !== null);
  const matchedSubstr = bugReview.descSnippet.text.slice(
    bugReview.descSnippet.matchRange.start,
    bugReview.descSnippet.matchRange.end,
  );
  assert.equal(matchedSubstr.toLowerCase(), "plan");
});

test("rankSlashPopupItems omits skills when skillsEnabled=false or already active", () => {
  const noSkills = rankSlashPopupItems("/bug-review", SAMPLE_OPS, SAMPLE_SKILLS, false, [], 10);
  assert.equal(noSkills.length, 0);

  const noSkillsBroad = rankSlashPopupItems("/bug", SAMPLE_OPS, SAMPLE_SKILLS, false, [], 10);
  assert.equal(noSkillsBroad.some((i) => i.kind === "skill"), false);

  const chip = { id: "skill:bug-review", kind: "skill", op: "bug-review", label: "bug-review", icon: "skill" };
  const deduped = rankSlashPopupItems("/bug-review", SAMPLE_OPS, SAMPLE_SKILLS, true, [chip], 10);
  assert.equal(deduped.some((i) => i.label === "bug-review"), false);
});

test("rankSlashPopupItems hides TUI-only screen/mouse from empty query and includes /run", () => {
  const empty = rankSlashPopupItems("/", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 20);
  const labels = empty.map((i) => i.label);
  assert.equal(labels[0], "plan");
  assert.ok(labels.includes("run"), "synthetic /run should be present");
  assert.ok(!labels.includes("screen fullscreen"), "screen subcommand hidden when unfiltered");
});

test("rankSlashPopupItems inline scope excludes immediate/bang ops and blocks fuzzy path traps", () => {
  const inlineAll = rankSlashPopupItems("/", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 30, "inline");
  const labels = inlineAll.map((i) => i.label);
  assert.ok(labels.includes("plan"));
  assert.ok(labels.includes("goal"));
  assert.ok(labels.includes("bug-review"));
  assert.ok(!labels.includes("clear"), "immediate /clear must never appear inline");
  assert.ok(!labels.includes("providers"), "immediate /providers must never appear inline");
  assert.ok(!labels.includes("run"), "/run shell bang must never appear inline");
  assert.ok(!labels.includes("chat rename"), "non-workflow subcommands excluded inline");

  // "/tmp" must NOT subsequence-match "system-prompt" on inline triggers!
  const tmpItems = rankSlashPopupItems("/tmp", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 10, "inline");
  assert.equal(tmpItems.length, 0);

  // "/etc" must NOT match inside "fetch" in descriptions on inline triggers!
  const etcItems = rankSlashPopupItems("/etc", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 10, "inline");
  assert.equal(etcItems.length, 0);

  // Word-boundary description match ("plan" in "plan-drift") still works inline!
  const planItems = rankSlashPopupItems("/plan", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 10, "inline");
  assert.ok(planItems.some((i) => i.label === "bug-review"));

  // Already-mounted command chip is omitted from popup.
  const planChip = { id: "cmd:plan", kind: "command", op: "plan", label: "plan", icon: "plan", modeTarget: "plan" };
  const afterPlan = rankSlashPopupItems("/plan", SAMPLE_OPS, SAMPLE_SKILLS, true, [planChip], 10, "inline");
  assert.equal(afterPlan.some((i) => i.op === "plan"), false);
});

test("extractSlashTrigger handles space boundaries, multi-line, chained tokens, and path/selection traps", () => {
  // Leading single-line with empty rest -> scope: "leading"
  assert.deepEqual(extractSlashTrigger("/pl", 3, 3, []), {
    start: 0,
    end: 3,
    raw: "/pl",
    query: "pl",
    scope: "leading",
  });
  assert.deepEqual(extractSlashTrigger("/chat res", 9, 9, []), {
    start: 0,
    end: 9,
    raw: "/chat res",
    query: "chat res",
    scope: "leading",
  });

  // Leading `/` when chips already mounted -> scope: "inline"
  const planChip = { id: "cmd:plan", kind: "command", op: "plan", label: "plan", icon: "plan", modeTarget: "plan" };
  assert.deepEqual(extractSlashTrigger("/gol", 4, 4, [planChip]), {
    start: 0,
    end: 4,
    raw: "/gol",
    query: "gol",
    scope: "inline",
  });

  // End of sentence after space -> scope: "inline"
  assert.deepEqual(extractSlashTrigger("fix auth /pl", 12, 12, []), {
    start: 9,
    end: 12,
    raw: "/pl",
    query: "pl",
    scope: "inline",
  });

  // Between two spaces (`fix /gol auth`, cursor at index 8 right before space) -> scope: "inline"
  assert.deepEqual(extractSlashTrigger("fix /gol auth", 8, 8, []), {
    start: 4,
    end: 8,
    raw: "/gol",
    query: "gol",
    scope: "inline",
  });

  // Start of input when prose follows caret (`/pl| fix auth`) -> scope: "inline"
  assert.deepEqual(extractSlashTrigger("/pl fix auth", 3, 3, []), {
    start: 0,
    end: 3,
    raw: "/pl",
    query: "pl",
    scope: "inline",
  });

  // Multi-line prompt -> scope: "inline"
  assert.deepEqual(extractSlashTrigger("line one\n/bug", 13, 13, []), {
    start: 9,
    end: 13,
    raw: "/bug",
    query: "bug",
    scope: "inline",
  });

  // Chained second slash token on same line (`/plan /gol`) -> triggers inline on `/gol`!
  assert.deepEqual(extractSlashTrigger("/plan /gol", 10, 10, []), {
    start: 6,
    end: 10,
    raw: "/gol",
    query: "gol",
    scope: "inline",
  });

  // Rejects active text selection, mid-word cursor, URLs, relative paths, fractions, and Unix paths!
  assert.equal(extractSlashTrigger("fix /pl", 4, 7, []), null); // selection active
  assert.equal(extractSlashTrigger("fix /plan bug", 7, 7, []), null); // mid-word before 'a'
  assert.equal(extractSlashTrigger("https://example.com/plan", 24, 24, []), null);
  assert.equal(extractSlashTrigger("src/plan", 8, 8, []), null);
  assert.equal(extractSlashTrigger("./plan", 6, 6, []), null);
  assert.equal(extractSlashTrigger("and/or", 6, 6, []), null);
  assert.equal(extractSlashTrigger("1/2", 3, 3, []), null);
  assert.equal(extractSlashTrigger("check /etc/nginx", 16, 16, []), null);
  assert.equal(extractSlashTrigger("/Users/robs/src", 15, 15, []), null);
  assert.equal(extractSlashTrigger("fix /plan ", 10, 10, []), null); // space after token closes trigger
});

test("spliceSlashTrigger removes only the slash token and normalizes horizontal spaces without eating newlines", () => {
  assert.deepEqual(spliceSlashTrigger("/plan", { start: 0, end: 5 }), {
    value: "",
    cursor: 0,
  });
  assert.deepEqual(spliceSlashTrigger("/plan fix auth", { start: 0, end: 5 }), {
    value: "fix auth",
    cursor: 0,
  });
  assert.deepEqual(spliceSlashTrigger("fix /plan auth", { start: 4, end: 9 }), {
    value: "fix auth",
    cursor: 4,
  });
  assert.deepEqual(spliceSlashTrigger("fix auth /plan", { start: 9, end: 14 }), {
    value: "fix auth ",
    cursor: 9,
  });
  assert.deepEqual(spliceSlashTrigger("line1\n/plan line2", { start: 6, end: 11 }), {
    value: "line1\nline2",
    cursor: 6,
  });
  assert.deepEqual(spliceSlashTrigger("line1\n/plan\nline2", { start: 6, end: 11 }), {
    value: "line1\n\nline2",
    cursor: 6,
  });
});

test("buildDescSnippet centers long descriptions around matched substring", () => {
  const longDesc =
    "A very long prefix of documentation text that precedes the important keyword planning inside a lengthy sentence that continues well past the maximum width.";
  const snip = buildDescSnippet(longDesc, "plan", 60);
  assert.equal(snip.prefixEllipsis, true);
  assert.equal(snip.suffixEllipsis, true);
  assert.ok(snip.matchRange !== null);
  assert.equal(
    snip.text.slice(snip.matchRange.start, snip.matchRange.end).toLowerCase(),
    "plan",
  );
});

test("addComposerChip enforces 3-slot composition [Mode, Workflow, ...Skills] and backend compatibility", () => {
  const items = rankSlashPopupItems("/", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 30);
  const planChip = popupItemToChip(items.find((i) => i.op === "plan"));
  const agentChip = popupItemToChip(items.find((i) => i.op === "agent"));
  const teamChip = popupItemToChip(items.find((i) => i.op === "team-lead"));
  const grillChip = popupItemToChip(items.find((i) => i.op === "grill"));
  const goalChip = popupItemToChip(items.find((i) => i.op === "goal"));
  const btwChip = popupItemToChip(items.find((i) => i.op === "btw"));
  const runChip = popupItemToChip(items.find((i) => i.op === "run"));
  const bugChip = popupItemToChip(items.find((i) => i.op === "bug-review"));
  const goChip = popupItemToChip(items.find((i) => i.op === "golang"));

  // [plan, bug-review, golang] with duplicate skill ignored.
  let chips = addComposerChip([], planChip);
  chips = addComposerChip(chips, bugChip);
  chips = addComposerChip(chips, goChip);
  chips = addComposerChip(chips, bugChip);
  assert.deepEqual(chips.map((c) => c.op), ["plan", "bug-review", "golang"]);

  // Adding grill while in incompatible `plan` mode drops `plan` and keeps skills!
  chips = addComposerChip(chips, grillChip);
  assert.deepEqual(chips.map((c) => c.op), ["grill", "bug-review", "golang"]);

  // Adding compatible `agent` mode stacks `[agent, grill, bug-review, golang]`!
  chips = addComposerChip(chips, agentChip);
  assert.deepEqual(chips.map((c) => c.op), ["agent", "grill", "bug-review", "golang"]);
  assert.equal(splitChipSlots(chips).mode?.op, "agent");
  assert.equal(splitChipSlots(chips).workflow?.op, "grill");

  // Switching workflow to `goal` and mode to `team-lead` keeps all 4 (`[team-lead, goal, ...]`)!
  chips = addComposerChip(chips, goalChip);
  chips = addComposerChip(chips, teamChip);
  assert.deepEqual(chips.map((c) => c.op), ["team-lead", "goal", "bug-review", "golang"]);

  // Switching mode to incompatible `plan` drops `goal` while keeping skills.
  chips = addComposerChip(chips, planChip);
  assert.deepEqual(chips.map((c) => c.op), ["plan", "bug-review", "golang"]);

  // Adding `btw` drops mode chip (`plan`) and keeps skills.
  chips = addComposerChip(chips, btwChip);
  assert.deepEqual(chips.map((c) => c.op), ["btw", "bug-review", "golang"]);

  // Adding `run` replaces everything (standalone shell command), and adding a skill drops `run`.
  chips = addComposerChip(chips, runChip);
  assert.deepEqual(chips.map((c) => c.op), ["run"]);
  chips = addComposerChip(chips, goChip);
  assert.deepEqual(chips.map((c) => c.op), ["golang"]);

  chips = removeComposerChip(chips, goChip.id);
  assert.deepEqual(chips, []);
});

test("buildChipSubmission handles mode_only, mode_and_prompt, mode_and_slash_op, slash_op, bang, and goal flags", () => {
  const planChip = { id: "cmd:plan", kind: "command", op: "plan", label: "plan", icon: "plan", modeTarget: "plan" };
  const teamChip = { id: "cmd:team-lead", kind: "command", op: "team-lead", label: "team-lead", icon: "team", modeTarget: "team-lead" };
  const runChip = { id: "cmd:run", kind: "command", op: "run", label: "run", icon: "shell", isBang: true };
  const goalChip = { id: "cmd:goal", kind: "command", op: "goal", label: "goal", icon: "goal" };
  const skillChip = { id: "skill:bug-review", kind: "skill", op: "bug-review", label: "bug-review", icon: "skill" };
  const goChip = { id: "skill:golang", kind: "skill", op: "golang", label: "golang", icon: "skill" };

  assert.deepEqual(buildChipSubmission([planChip], "", false), {
    kind: "mode_only",
    modeTarget: "plan",
  });
  assert.deepEqual(buildChipSubmission([planChip, skillChip, goChip], "audit auth", false), {
    kind: "mode_and_prompt",
    modeTarget: "plan",
    text: "@skill:bug-review @skill:golang audit auth",
  });
  assert.deepEqual(buildChipSubmission([planChip], "", true), {
    kind: "mode_and_prompt",
    modeTarget: "plan",
    text: "",
  });
  assert.deepEqual(buildChipSubmission([runChip], "   ", false), {
    kind: "error",
    message: "Usage: /run <command>",
  });
  assert.deepEqual(buildChipSubmission([runChip], "git status", false), {
    kind: "bang",
    text: "/run git status",
  });
  assert.deepEqual(buildChipSubmission([goalChip, skillChip], "fix tests", false), {
    kind: "slash_op",
    op: "goal",
    args: "@skill:bug-review fix tests",
  });
  // Combined mode + workflow + multiple skills + --interview flag hoisting!
  assert.deepEqual(
    buildChipSubmission([teamChip, goalChip, goChip, skillChip], "--interview build service", false),
    {
      kind: "mode_and_slash_op",
      modeTarget: "team-lead",
      op: "goal",
      args: "--interview @skill:golang @skill:bug-review build service",
    },
  );
  assert.deepEqual(buildChipSubmission([skillChip], "review PR", false), {
    kind: "prompt",
    text: "@skill:bug-review review PR",
  });

  const spacedSkill = {
    id: "skill:my skill (v1).",
    kind: "skill",
    op: "my skill (v1).",
    label: "my skill (v1).",
    icon: "skill",
  };
  assert.equal(escapeAtMentionToken("my skill (v1)."), "my\\ skill\\ \\(v1\\)\\.");
  assert.deepEqual(buildChipSubmission([spacedSkill], "run audit", false), {
    kind: "prompt",
    text: "@skill:my\\ skill\\ \\(v1\\)\\. run audit",
  });
});

test("extractLeadingSlashChain parses pasted chains and leaves single built-in commands untouched", () => {
  const chain1 = extractLeadingSlashChain(
    "/plan /golang /bug-review audit auth\nwith tests",
    SAMPLE_OPS,
    SAMPLE_SKILLS,
    true,
  );
  assert.ok(chain1 !== null);
  assert.deepEqual(chain1.chips.map((c) => c.op), ["plan", "golang", "bug-review"]);
  assert.equal(chain1.restText, "audit auth\nwith tests");

  const chain2 = extractLeadingSlashChain(
    "/team-lead /goal /golang --interview build cluster",
    SAMPLE_OPS,
    SAMPLE_SKILLS,
    true,
  );
  assert.ok(chain2 !== null);
  assert.deepEqual(chain2.chips.map((c) => c.op), ["team-lead", "goal", "golang"]);
  assert.equal(chain2.restText, "--interview build cluster");

  // Single mode with prompt text (`/plan audit auth`) converts cleanly instead of failing `Usage: /plan`.
  const singleModeWithText = extractLeadingSlashChain("/plan audit auth", SAMPLE_OPS, SAMPLE_SKILLS, true);
  assert.ok(singleModeWithText !== null);
  assert.deepEqual(singleModeWithText.chips.map((c) => c.op), ["plan"]);
  assert.equal(singleModeWithText.restText, "audit auth");

  // Single enabled skill (`/bug-review check auth.go`) converts cleanly instead of `Unknown command`.
  const singleSkill = extractLeadingSlashChain("/bug-review check auth.go", SAMPLE_OPS, SAMPLE_SKILLS, true);
  assert.ok(singleSkill !== null);
  assert.deepEqual(singleSkill.chips.map((c) => c.op), ["bug-review"]);
  assert.equal(singleSkill.restText, "check auth.go");

  // Bare mode, `/goal status`, `/chat rename`, `/run ls`, and Unix paths return null!
  assert.equal(extractLeadingSlashChain("/plan", SAMPLE_OPS, SAMPLE_SKILLS, true), null);
  assert.equal(extractLeadingSlashChain("/goal status", SAMPLE_OPS, SAMPLE_SKILLS, true), null);
  assert.equal(extractLeadingSlashChain("/goal fix tests", SAMPLE_OPS, SAMPLE_SKILLS, true), null);
  assert.equal(extractLeadingSlashChain("/chat rename foo", SAMPLE_OPS, SAMPLE_SKILLS, true), null);
  assert.equal(extractLeadingSlashChain("/run ls -la", SAMPLE_OPS, SAMPLE_SKILLS, true), null);
  assert.equal(extractLeadingSlashChain("/etc/nginx/nginx.conf", SAMPLE_OPS, SAMPLE_SKILLS, true), null);
});

test("shouldFallThroughToArgCompletion triggers on trailing space or args after leaf ops", () => {
  assert.equal(shouldFallThroughToArgCompletion("/", SAMPLE_OPS), false);
  assert.equal(shouldFallThroughToArgCompletion("/theme", SAMPLE_OPS), false);
  assert.equal(shouldFallThroughToArgCompletion("/theme ", SAMPLE_OPS), true);
  assert.equal(shouldFallThroughToArgCompletion("/theme dracula", SAMPLE_OPS), true);
  assert.equal(shouldFallThroughToArgCompletion("/chat ", SAMPLE_OPS), false);
  assert.equal(shouldFallThroughToArgCompletion("/chat res", SAMPLE_OPS), false);
  assert.equal(shouldFallThroughToArgCompletion("/chat resume ", SAMPLE_OPS), true);
  assert.equal(shouldFallThroughToArgCompletion("/chat resume s1", SAMPLE_OPS), true);
});

test("encodeComposerDraftText and decodeComposerDraftText round-trip multi-slot chips and plain text", () => {
  const teamChip = {
    id: "cmd:team-lead",
    kind: "command",
    op: "team-lead",
    label: "team-lead",
    icon: "team",
    modeTarget: "team-lead",
  };
  const goalChip = {
    id: "cmd:goal",
    kind: "command",
    op: "goal",
    label: "goal",
    icon: "goal",
  };
  const skillChip = {
    id: "skill:golang",
    kind: "skill",
    op: "golang",
    label: "golang",
    icon: "skill",
  };

  assert.equal(encodeComposerDraftText("hello world", []), "hello world");
  assert.deepEqual(decodeComposerDraftText("hello world"), {
    text: "hello world",
    chips: [],
  });

  const combined = encodeComposerDraftText("delete old migrations", [teamChip, goalChip, skillChip]);
  assert.deepEqual(decodeComposerDraftText(combined), {
    text: "delete old migrations",
    chips: [teamChip, goalChip, skillChip],
  });

  const literal = "\x1esag-chips-v1:not-json";
  const wrapped = encodeComposerDraftText(literal, []);
  assert.notEqual(wrapped, literal);
  assert.deepEqual(decodeComposerDraftText(wrapped), { text: literal, chips: [] });

  assert.deepEqual(decodeComposerDraftText("\x1esag-chips-v1:{bad json"), {
    text: "\x1esag-chips-v1:{bad json",
    chips: [],
  });
});

test("slashSkillCatalogEqual detects unchanged vs changed skill catalogs", () => {
  const base = [
    { name: "golang", description: "Go engineering", disabled: false },
    { name: "bug-review", description: "Review code" },
  ];
  const identicalCopy = [
    { name: "golang", description: "Go engineering", disabled: false },
    { name: "bug-review", description: "Review code", disabled: false },
  ];
  assert.equal(slashSkillCatalogEqual(true, base, true, identicalCopy), true);
  assert.equal(slashSkillCatalogEqual(true, base, false, identicalCopy), false);
  assert.equal(
    slashSkillCatalogEqual(true, base, true, [
      { name: "golang", description: "Go engineering", disabled: true },
      { name: "bug-review", description: "Review code" },
    ]),
    false,
  );
  assert.equal(
    slashSkillCatalogEqual(true, base, true, [
      { name: "golang", description: "Updated desc", disabled: false },
      { name: "bug-review", description: "Review code" },
    ]),
    false,
  );
  assert.equal(slashSkillCatalogEqual(true, base, true, base.slice(0, 1)), false);
});

test("reconcileSlashPopupSelection preserves highlighted item id and clamps on removal", () => {
  const items = rankSlashPopupItems("/a", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 14, "leading");
  assert.ok(items.length >= 3, "expected at least 3 ranked items for /a");
  const target = items[2];
  assert.ok(target);

  // When a new item is inserted above the selected row, selection follows the item id.
  const shifted = [
    { ...target, id: "skill:aaa-new", op: "aaa-new", label: "aaa-new" },
    ...items,
  ];
  assert.equal(reconcileSlashPopupSelection(target.id, 2, shifted, 14), 3);

  // When the highlighted item disappears, selection clamps to previous index instead of 0.
  const withoutTarget = items.filter((item) => item.id !== target.id);
  assert.equal(
    reconcileSlashPopupSelection(target.id, 2, withoutTarget, 14),
    Math.min(2, withoutTarget.length - 1),
  );

  // Empty list and negative index safely return 0.
  assert.equal(reconcileSlashPopupSelection("cmd:agent", 3, [], 14), 0);
  assert.equal(reconcileSlashPopupSelection(null, -1, items, 14), 0);
  // Clamps to maxVisible - 1 when list exceeds maxVisible.
  assert.equal(reconcileSlashPopupSelection(null, 20, items, 2), 1);
});
