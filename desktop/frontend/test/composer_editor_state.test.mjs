import assert from "node:assert/strict";
import test from "node:test";
import { isolateHistory, redo, undo } from "@codemirror/commands";
import { EditorState } from "@codemirror/state";
import {
  createComposerChipExtensions,
  extractChipSpansFromState,
  setChipSpansEffect,
} from "../src/composer_editor.ts";
import {
  planInlineChipInsert,
  planInlineChipRemoval,
} from "../src/composer_inline_model.ts";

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

const SKILL_GO = {
  id: "skill:golang",
  kind: "skill",
  op: "golang",
  label: "golang",
  icon: "skill",
};

/** Minimal headless EditorView shim supporting `@codemirror/commands` undo/redo. */
function makeHeadlessEditor(initialDoc = "") {
  let state = EditorState.create({
    doc: initialDoc,
    extensions: createComposerChipExtensions(),
  });
  const target = {
    get state() {
      return state;
    },
    dispatch(...specs) {
      state = state.update(...specs).state;
    },
  };
  return {
    get state() {
      return state;
    },
    dispatch(spec) {
      target.dispatch(spec);
    },
    undo() {
      return undo(target);
    },
    redo() {
      return redo(target);
    },
  };
}

test("CM6 chipField maps offsets on surrounding edits and restores chips on undo/redo", () => {
  const ed = makeHeadlessEditor("/pl");

  // 1. Insert [plan] inline chip via popup transaction.
  const ins = planInlineChipInsert(
    ed.state.doc.toString(),
    extractChipSpansFromState(ed.state),
    { start: 0, end: 3 },
    PLAN_CHIP,
  );
  ed.dispatch({
    changes: ins.changes,
    selection: { anchor: ins.nextCursor },
    effects: setChipSpansEffect.of(ins.nextSpans),
    annotations: isolateHistory.of("full"),
  });
  assert.equal(ed.state.doc.toString(), "/plan ");
  assert.deepEqual(extractChipSpansFromState(ed.state), [
    { from: 0, to: 5, chip: PLAN_CHIP },
  ]);

  // 2. Insert text BEFORE [plan] -> chip range shifts automatically.
  ed.dispatch({
    changes: { from: 0, to: 0, insert: "hey " },
    annotations: isolateHistory.of("full"),
  });
  assert.equal(ed.state.doc.toString(), "hey /plan ");
  assert.deepEqual(extractChipSpansFromState(ed.state), [
    { from: 4, to: 9, chip: PLAN_CHIP },
  ]);

  // 3. Delete chip via raw Backspace-like range delete (no explicit effect).
  ed.dispatch({
    changes: { from: 4, to: 9, insert: "" },
    annotations: isolateHistory.of("full"),
  });
  assert.equal(ed.state.doc.toString(), "hey  ");
  assert.deepEqual(extractChipSpansFromState(ed.state), []);

  // 4. Undo restores BOTH the text AND the styled chip widget!
  assert.equal(ed.undo(), true);
  assert.equal(ed.state.doc.toString(), "hey /plan ");
  assert.deepEqual(extractChipSpansFromState(ed.state), [
    { from: 4, to: 9, chip: PLAN_CHIP },
  ]);

  // 5. Redo removes BOTH again cleanly.
  assert.equal(ed.redo(), true);
  assert.equal(ed.state.doc.toString(), "hey  ");
  assert.deepEqual(extractChipSpansFromState(ed.state), []);

  // 6. Undo all the way back past the original chip insertion -> restores "/pl" with 0 chips.
  assert.equal(ed.undo(), true); // restores "hey /plan "
  assert.equal(ed.undo(), true); // restores "/plan "
  assert.equal(ed.undo(), true); // restores "/pl"
  assert.equal(ed.state.doc.toString(), "/pl");
  assert.deepEqual(extractChipSpansFromState(ed.state), []);
});

test("CM6 undo/redo cleanly restores evicted mode chip when replacing [plan] with [debug]", () => {
  const ed = makeHeadlessEditor("/plan fix /deb");
  ed.dispatch({
    effects: setChipSpansEffect.of([{ from: 0, to: 5, chip: PLAN_CHIP }]),
    annotations: isolateHistory.of("full"),
  });

  const swap = planInlineChipInsert(
    ed.state.doc.toString(),
    extractChipSpansFromState(ed.state),
    { start: 10, end: 14 },
    DEBUG_CHIP,
  );
  ed.dispatch({
    changes: swap.changes,
    selection: { anchor: swap.nextCursor },
    effects: setChipSpansEffect.of(swap.nextSpans),
    annotations: isolateHistory.of("full"),
  });
  assert.equal(ed.state.doc.toString(), "fix /debug ");
  assert.equal(extractChipSpansFromState(ed.state)[0]?.chip.id, "cmd:debug");

  // Undo restores [plan] and "/deb"
  assert.equal(ed.undo(), true);
  assert.equal(ed.state.doc.toString(), "/plan fix /deb");
  assert.deepEqual(extractChipSpansFromState(ed.state), [
    { from: 0, to: 5, chip: PLAN_CHIP },
  ]);

  // Redo re-applies [debug] and evicts [plan]
  assert.equal(ed.redo(), true);
  assert.equal(ed.state.doc.toString(), "fix /debug ");
  assert.equal(extractChipSpansFromState(ed.state)[0]?.chip.id, "cmd:debug");
});

test("CM6 chip removal via x-click plan and partial interior edit drops corrupt chip cleanly", () => {
  const ed = makeHeadlessEditor("use @skill:golang here");
  ed.dispatch({
    effects: setChipSpansEffect.of([{ from: 4, to: 17, chip: SKILL_GO }]),
    annotations: isolateHistory.of("full"),
  });

  // Remove via × button plan
  const rem = planInlineChipRemoval(
    ed.state.doc.toString(),
    extractChipSpansFromState(ed.state),
    "skill:golang",
  );
  assert.ok(rem);
  ed.dispatch({
    changes: rem.changes,
    selection: { anchor: rem.nextCursor },
    effects: setChipSpansEffect.of(rem.nextSpans),
    annotations: isolateHistory.of("full"),
  });
  assert.equal(ed.state.doc.toString(), "use here");
  assert.deepEqual(extractChipSpansFromState(ed.state), []);

  // Undo restores the inline skill chip at [4..17]
  assert.equal(ed.undo(), true);
  assert.equal(ed.state.doc.toString(), "use @skill:golang here");
  assert.deepEqual(extractChipSpansFromState(ed.state), [
    { from: 4, to: 17, chip: SKILL_GO },
  ]);

  // Programmatic edit corrupting interior of chip text drops the stale widget safely
  ed.dispatch({
    changes: { from: 10, to: 12, insert: "XX" },
    annotations: isolateHistory.of("full"),
  });
  assert.deepEqual(extractChipSpansFromState(ed.state), []);
});

test("CM6 select-all delete of multiple chips + prose restores all chips on undo", () => {
  const doc = "/plan use @skill:golang here";
  const initialSpans = [
    { from: 0, to: 5, chip: PLAN_CHIP },
    { from: 10, to: 23, chip: SKILL_GO },
  ];
  const ed = makeHeadlessEditor(doc);
  ed.dispatch({
    effects: setChipSpansEffect.of(initialSpans),
    annotations: isolateHistory.of("full"),
  });

  // Select-all and delete entire document in one transaction.
  ed.dispatch({
    changes: { from: 0, to: doc.length, insert: "" },
    annotations: isolateHistory.of("full"),
  });
  assert.equal(ed.state.doc.toString(), "");
  assert.deepEqual(extractChipSpansFromState(ed.state), []);

  // Single undo restores full text + both inline chip widgets.
  assert.equal(ed.undo(), true);
  assert.equal(ed.state.doc.toString(), doc);
  assert.deepEqual(extractChipSpansFromState(ed.state), initialSpans);

  // Single redo empties both again.
  assert.equal(ed.redo(), true);
  assert.equal(ed.state.doc.toString(), "");
  assert.deepEqual(extractChipSpansFromState(ed.state), []);
});
