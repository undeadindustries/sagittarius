import assert from "node:assert/strict";
import test from "node:test";
import {
  chipDocToken,
  decodeInlineComposerDraft,
  encodeInlineComposerDraft,
  extractInlineSubmission,
  hasNonChipText,
  hasOnlyChipsAndWhitespace,
  maskChipRanges,
  normalizeInlineChipSpans,
  planInlineChipInsert,
  planInlineChipRemoval,
  planProgrammaticChipInsert,
  upgradeLegacyChipsToInline,
} from "../src/composer_inline_model.ts";
import {
  encodeComposerDraftText,
  extractSlashTrigger,
} from "../src/slash_chips_model.ts";

const PLAN_CHIP = {
  id: "cmd:plan",
  kind: "command",
  op: "plan",
  label: "plan",
  icon: "plan",
  modeTarget: "plan",
};

const DEBUG_CHIP = {
  id: "cmd:debug",
  kind: "command",
  op: "debug",
  label: "debug",
  icon: "debug",
  modeTarget: "debug",
};

const GOAL_CHIP = {
  id: "cmd:goal",
  kind: "command",
  op: "goal",
  label: "goal",
  icon: "goal",
};

const BTW_CHIP = {
  id: "cmd:btw",
  kind: "command",
  op: "btw",
  label: "btw",
  icon: "btw",
};

const RUN_CHIP = {
  id: "cmd:run",
  kind: "command",
  op: "run",
  label: "run",
  icon: "shell",
  isBang: true,
};

const SKILL_GO = {
  id: "skill:golang",
  kind: "skill",
  op: "golang",
  label: "golang",
  icon: "skill",
};

const SKILL_ARCH = {
  id: "skill:systems-architect-expertise",
  kind: "skill",
  op: "systems-architect-expertise",
  label: "systems-architect-expertise",
  icon: "skill",
};

const SKILL_SPACE = {
  id: "skill:my skill",
  kind: "skill",
  op: "my skill",
  label: "my skill",
  icon: "skill",
};

test("maskChipRanges preserves offsets and blocks phantom triggers right after a chip", () => {
  const doc = "/plan @skill:golang fix /bug";
  const spans = [
    { from: 0, to: 5, chip: PLAN_CHIP },
    { from: 6, to: 19, chip: SKILL_GO },
  ];
  const masked = maskChipRanges(doc, spans);
  assert.equal(masked.length, doc.length);
  assert.equal(masked, "                    fix /bug");

  // Caret immediately after /plan chip must NOT re-trigger slash popup.
  assert.equal(
    extractSlashTrigger(masked, 5, 5, [PLAN_CHIP, SKILL_GO]),
    null,
  );
  // Caret immediately after @skill:golang chip must NOT re-trigger @mention.
  assert.equal(/(?:^|\s)@[^\s]*$/.test(masked.slice(0, 19)), false);

  // Caret at `/bug` mid-sentence detects inline trigger with exact doc offsets.
  const trig = extractSlashTrigger(masked, doc.length, doc.length, [PLAN_CHIP, SKILL_GO]);
  assert.deepEqual(trig, {
    start: 24,
    end: 28,
    raw: "/bug",
    query: "bug",
    scope: "inline",
  });
});

test("planInlineChipInsert inserts at offset 0 and mid-sentence on line 2 cleanly", () => {
  const step1 = planInlineChipInsert("/pl", [], { start: 0, end: 3 }, PLAN_CHIP);
  assert.equal(step1.nextText, "/plan ");
  assert.equal(step1.nextCursor, 6);
  assert.deepEqual(step1.nextSpans, [{ from: 0, to: 5, chip: PLAN_CHIP }]);
  assert.equal(hasOnlyChipsAndWhitespace(step1.nextText, step1.nextSpans), true);

  // User types text across two lines and triggers /sys in the middle of line 2.
  const line2Doc = "/plan How do apps do it?\nblah blah /sys dss";
  const step2 = planInlineChipInsert(
    line2Doc,
    step1.nextSpans,
    { start: 35, end: 39 },
    SKILL_ARCH,
  );
  assert.equal(
    step2.nextText,
    "/plan How do apps do it?\nblah blah @skill:systems-architect-expertise dss",
  );
  assert.equal(step2.nextSpans.length, 2);
  assert.deepEqual(step2.nextSpans[0], { from: 0, to: 5, chip: PLAN_CHIP });
  assert.deepEqual(step2.nextSpans[1], {
    from: 35,
    to: 35 + chipDocToken(SKILL_ARCH).length,
    chip: SKILL_ARCH,
  });
  // Existing space after trigger is reused, cursor lands right after that space before "dss".
  assert.equal(step2.nextText.slice(step2.nextCursor), "dss");
  assert.equal(hasOnlyChipsAndWhitespace(step2.nextText, step2.nextSpans), false);
  assert.equal(hasNonChipText(step2.nextText, step2.nextSpans), true);
});

test("planInlineChipInsert enforces 3-slot compatibility and skill deduplication", () => {
  // Replacing [plan] at offset 0 when user types /deb on line 2 evicts [plan] cleanly.
  const doc = "/plan fix auth\nactually /deb now";
  const spans = [{ from: 0, to: 5, chip: PLAN_CHIP }];
  const res = planInlineChipInsert(doc, spans, { start: 24, end: 28 }, DEBUG_CHIP);
  assert.equal(res.nextText, "fix auth\nactually /debug now");
  assert.equal(res.nextSpans.length, 1);
  assert.equal(res.nextSpans[0]?.chip.id, "cmd:debug");
  assert.equal(
    res.nextText.slice(res.nextSpans[0].from, res.nextSpans[0].to),
    "/debug",
  );

  // Duplicate skill removes only the typed `/gol` trigger without adding a second chip.
  const dupDoc = "@skill:golang check /gol auth";
  const dupSpans = [{ from: 0, to: 13, chip: SKILL_GO }];
  const dupRes = planInlineChipInsert(dupDoc, dupSpans, { start: 20, end: 24 }, SKILL_GO);
  assert.equal(dupRes.nextText, "@skill:golang check auth");
  assert.deepEqual(dupRes.nextSpans, dupSpans);

  // Inserting /run evicts incompatible mode + skill chips.
  const runDoc = "/plan @skill:golang /ru";
  const runSpans = [
    { from: 0, to: 5, chip: PLAN_CHIP },
    { from: 6, to: 19, chip: SKILL_GO },
  ];
  const runRes = planInlineChipInsert(runDoc, runSpans, { start: 20, end: 23 }, RUN_CHIP);
  assert.equal(runRes.nextText, "/run ");
  assert.deepEqual(runRes.nextSpans, [{ from: 0, to: 4, chip: RUN_CHIP }]);
});

test("planInlineChipRemoval cleans up redundant horizontal space without eating newlines", () => {
  // Leading chip
  const lead = planInlineChipRemoval(
    "/plan fix auth",
    [{ from: 0, to: 5, chip: PLAN_CHIP }],
    "cmd:plan",
  );
  assert.ok(lead);
  assert.equal(lead.nextText, "fix auth");
  assert.equal(lead.nextCursor, 0);
  assert.deepEqual(lead.nextSpans, []);

  // Mid-sentence chip
  const mid = planInlineChipRemoval(
    "use @skill:golang here",
    [{ from: 4, to: 17, chip: SKILL_GO }],
    "skill:golang",
  );
  assert.ok(mid);
  assert.equal(mid.nextText, "use here");
  assert.equal(mid.nextCursor, 4);

  // Chip immediately before newline preserves newline
  const nl = planInlineChipRemoval(
    "line1 @skill:golang\nline2",
    [{ from: 6, to: 19, chip: SKILL_GO }],
    "skill:golang",
  );
  assert.ok(nl);
  assert.equal(nl.nextText, "line1\nline2");
});

test("planProgrammaticChipInsert prepends /btw without duplicating", () => {
  const first = planProgrammaticChipInsert("what is this?", [], BTW_CHIP);
  assert.equal(first.nextText, "/btw what is this?");
  assert.deepEqual(first.nextSpans, [{ from: 0, to: 4, chip: BTW_CHIP }]);

  const second = planProgrammaticChipInsert(first.nextText, first.nextSpans, BTW_CHIP);
  assert.equal(second.changes.length, 0);
  assert.equal(second.nextText, first.nextText);
});

test("extractInlineSubmission keeps @skill inline for prompts/btw and hoists for /goal", () => {
  // Mode + inline mid-sentence skill -> keeps @skill in place
  const promptSub = extractInlineSubmission(
    "/plan Use @skill:systems-architect-expertise to audit auth",
    [
      { from: 0, to: 5, chip: PLAN_CHIP },
      { from: 10, to: 44, chip: SKILL_ARCH },
    ],
    false,
  );
  assert.deepEqual(promptSub, {
    kind: "mode_and_prompt",
    modeTarget: "plan",
    text: "Use @skill:systems-architect-expertise to audit auth",
  });

  // Bare mode chip -> mode_only
  assert.deepEqual(
    extractInlineSubmission("/plan ", [{ from: 0, to: 5, chip: PLAN_CHIP }], false),
    { kind: "mode_only", modeTarget: "plan" },
  );

  // /btw keeps inline skill in place
  assert.deepEqual(
    extractInlineSubmission(
      "/btw explain @skill:golang channels",
      [
        { from: 0, to: 4, chip: BTW_CHIP },
        { from: 13, to: 26, chip: SKILL_GO },
      ],
      false,
    ),
    { kind: "slash_op", op: "btw", args: "explain @skill:golang channels" },
  );

  // /goal hoists mid-sentence skill after --interview flag
  assert.deepEqual(
    extractInlineSubmission(
      "/goal --interview build auth with @skill:golang",
      [
        { from: 0, to: 5, chip: GOAL_CHIP },
        { from: 34, to: 47, chip: SKILL_GO },
      ],
      false,
    ),
    { kind: "slash_op", op: "goal", args: "--interview @skill:golang build auth with" },
  );

  // Escaped space in skill name
  assert.deepEqual(
    extractInlineSubmission(
      "check @skill:my\\ skill now",
      [{ from: 6, to: 22, chip: SKILL_SPACE }],
      false,
    ),
    { kind: "prompt", text: "check @skill:my\\ skill now" },
  );
});

test("encodeInlineComposerDraft / decodeInlineComposerDraft support plain, v1, and v2 safely", () => {
  // Plain text passes through unchanged
  assert.equal(encodeInlineComposerDraft("hello world", []), "hello world");
  assert.deepEqual(decodeInlineComposerDraft("hello world"), {
    text: "hello world",
    spans: [],
  });

  // v2 round-trip preserves exact mid-sentence positions
  const doc = "Check @skill:golang on line 1\nand /plan line 2";
  const spans = [
    { from: 6, to: 19, chip: SKILL_GO },
    { from: 34, to: 39, chip: PLAN_CHIP },
  ];
  const encoded = encodeInlineComposerDraft(doc, spans);
  assert.ok(encoded.startsWith("\x1esag-chips-v2:"));
  assert.deepEqual(decodeInlineComposerDraft(encoded), { text: doc, spans });

  // Legacy v1 drafts upgrade cleanly to inline spans at offset 0
  const v1Raw = encodeComposerDraftText("audit auth", [PLAN_CHIP, SKILL_GO]);
  const upgraded = decodeInlineComposerDraft(v1Raw);
  assert.equal(upgraded.text, "/plan @skill:golang audit auth");
  assert.deepEqual(upgraded.spans, [
    { from: 0, to: 5, chip: PLAN_CHIP },
    { from: 6, to: 19, chip: SKILL_GO },
  ]);

  // Legacy v1 draft with chips only
  const v1ChipsOnly = upgradeLegacyChipsToInline("", [PLAN_CHIP]);
  assert.equal(v1ChipsOnly.text, "/plan ");
  assert.deepEqual(v1ChipsOnly.spans, [{ from: 0, to: 5, chip: PLAN_CHIP }]);

  // Corrupt / mismatched spans in v2 are silently dropped without throwing
  const bad = `\x1esag-chips-v2:${JSON.stringify({
    text: "short",
    spans: [
      { from: 0, to: 5, chip: PLAN_CHIP }, // "short" != "/plan"
      { from: 0, to: 99, chip: SKILL_GO },
    ],
  })}`;
  assert.deepEqual(decodeInlineComposerDraft(bad), { text: "short", spans: [] });
  assert.deepEqual(
    normalizeInlineChipSpans("short", [{ from: 0, to: 5, chip: PLAN_CHIP }]),
    [],
  );
});
