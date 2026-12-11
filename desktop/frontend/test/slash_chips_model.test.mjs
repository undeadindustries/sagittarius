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
  iconKindForCommand,
  popupItemToChip,
  rankSlashPopupItems,
  removeComposerChip,
  shouldFallThroughToArgCompletion,
} from "../src/slash_chips_model.ts";

const SAMPLE_OPS = [
  { op: "plan", description: "Switch to plan mode (shortcut for /mode plan)" },
  { op: "ask", description: "Switch to ask mode (shortcut for /mode ask)" },
  { op: "debug", description: "Switch to debug mode (shortcut for /mode debug)" },
  { op: "agent", description: "Switch to agent mode (shortcut for /mode agent)" },
  { op: "grill", description: "Socratic interrogation mode: interview to align on a plan", args: "[<topic>|status]" },
  { op: "goal", description: "Autonomous run-until-done mode", args: "[<objective>|status]" },
  { op: "clear", description: "Clear conversation history" },
  { op: "providers", description: "Configure AI providers" },
  { op: "chat rename", description: "Rename current session", args: "<name>" },
  { op: "chat resume", description: "Resume a previous session", args: "[<id>]" },
  { op: "theme", description: "Switch UI theme", args: "[<name>]" },
  { op: "proceed", description: "Execute pending plan", args: "[<path>]" },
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
    name: "disabled-skill",
    description: "Should never appear when disabled.",
    disabled: true,
  },
];

test("classifySlashBehavior separates chip commands from immediate ops", () => {
  assert.equal(classifySlashBehavior(SAMPLE_OPS[0]), "chip"); // plan
  assert.equal(classifySlashBehavior(SAMPLE_OPS[4]), "chip"); // grill
  assert.equal(classifySlashBehavior(SAMPLE_OPS[5]), "chip"); // goal
  assert.equal(classifySlashBehavior(SAMPLE_OPS[8]), "chip"); // chat rename <name>
  assert.equal(classifySlashBehavior(SAMPLE_OPS[6]), "immediate"); // clear
  assert.equal(classifySlashBehavior(SAMPLE_OPS[7]), "immediate"); // providers
  assert.equal(classifySlashBehavior(SAMPLE_OPS[11]), "chip"); // proceed [<path>]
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

test("addComposerChip stacks unique skills and swaps primary command chip at index 0", () => {
  const items = rankSlashPopupItems("/", SAMPLE_OPS, SAMPLE_SKILLS, true, [], 30);
  const planChip = popupItemToChip(items.find((i) => i.op === "plan"));
  const grillChip = popupItemToChip(items.find((i) => i.op === "grill"));
  const bugChip = popupItemToChip(items.find((i) => i.op === "bug-review"));
  const goChip = popupItemToChip(items.find((i) => i.op === "golang"));

  let chips = addComposerChip([], planChip);
  chips = addComposerChip(chips, bugChip);
  chips = addComposerChip(chips, goChip);
  chips = addComposerChip(chips, bugChip); // duplicate skill ignored
  assert.deepEqual(chips.map((c) => c.op), ["plan", "bug-review", "golang"]);

  // Adding another primary command replaces "plan" and keeps it first.
  chips = addComposerChip(chips, grillChip);
  assert.deepEqual(chips.map((c) => c.op), ["grill", "bug-review", "golang"]);

  chips = removeComposerChip(chips, bugChip.id);
  assert.deepEqual(chips.map((c) => c.op), ["grill", "golang"]);
});

test("buildChipSubmission handles mode_only, mode_and_prompt, slash_op, bang, and skills", () => {
  const planChip = { id: "cmd:plan", kind: "command", op: "plan", label: "plan", icon: "plan", modeTarget: "plan" };
  const runChip = { id: "cmd:run", kind: "command", op: "run", label: "run", icon: "shell", isBang: true };
  const goalChip = { id: "cmd:goal", kind: "command", op: "goal", label: "goal", icon: "goal" };
  const skillChip = { id: "skill:bug-review", kind: "skill", op: "bug-review", label: "bug-review", icon: "skill" };

  assert.deepEqual(buildChipSubmission([planChip], "", false), {
    kind: "mode_only",
    modeTarget: "plan",
  });
  assert.deepEqual(buildChipSubmission([planChip, skillChip], "audit auth", false), {
    kind: "mode_and_prompt",
    modeTarget: "plan",
    text: "@skill:bug-review audit auth",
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
  assert.deepEqual(buildChipSubmission([skillChip], "review PR", false), {
    kind: "prompt",
    text: "@skill:bug-review review PR",
  });

  // Skill names with spaces, delimiter punctuation, and trailing dots are escaped
  // to round-trip through internal/atmention scanPath as a single token.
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

test("encodeComposerDraftText and decodeComposerDraftText round-trip chips and plain text", () => {
  const planChip = {
    id: "cmd:plan",
    kind: "command",
    op: "plan",
    label: "plan",
    icon: "plan",
    modeTarget: "plan",
  };
  const skillChip = {
    id: "skill:golang",
    kind: "skill",
    op: "golang",
    label: "golang",
    icon: "skill",
  };

  // Plain text without chips passes through untouched.
  assert.equal(encodeComposerDraftText("hello world", []), "hello world");
  assert.deepEqual(decodeComposerDraftText("hello world"), {
    text: "hello world",
    chips: [],
  });

  // Chip-only draft is non-empty and restores cleanly.
  const chipOnly = encodeComposerDraftText("", [planChip]);
  assert.ok(chipOnly.length > 0);
  assert.deepEqual(decodeComposerDraftText(chipOnly), {
    text: "",
    chips: [planChip],
  });

  // Chip + text round-trip.
  const combined = encodeComposerDraftText("delete old migrations", [planChip, skillChip]);
  assert.deepEqual(decodeComposerDraftText(combined), {
    text: "delete old migrations",
    chips: [planChip, skillChip],
  });

  // Literal envelope prefix in plain text round-trips losslessly.
  const literal = "\x1esag-chips-v1:not-json";
  const wrapped = encodeComposerDraftText(literal, []);
  assert.notEqual(wrapped, literal);
  assert.deepEqual(decodeComposerDraftText(wrapped), { text: literal, chips: [] });

  // Corrupt envelope payload falls back gracefully without throwing.
  assert.deepEqual(decodeComposerDraftText("\x1esag-chips-v1:{bad json"), {
    text: "\x1esag-chips-v1:{bad json",
    chips: [],
  });
});
