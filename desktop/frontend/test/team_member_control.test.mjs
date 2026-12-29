import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

import { resolveLeasedComposerState, resolveQueueDrain } from "../src/workspace_helpers.ts";

const idle = {
  queuedCount: 1,
  busy: false,
  leadBusy: false,
  projectLocked: false,
  effectiveMode: "agent",
};

test("resolveQueueDrain decides empty, wait, restore, or send", () => {
  const cases = [
    { name: "nothing queued", input: { ...idle, queuedCount: 0, leadBusy: true }, want: "empty" },
    { name: "turn still running", input: { ...idle, busy: true, leadBusy: true }, want: "wait" },
    { name: "idle and unlocked", input: idle, want: "send" },
    { name: "Team Lead working on this member", input: { ...idle, leadBusy: true }, want: "restore" },
    {
      name: "Team Lead working on this member in ask mode",
      input: { ...idle, leadBusy: true, effectiveMode: "ask" },
      want: "restore",
    },
    { name: "sibling write lock in agent mode", input: { ...idle, projectLocked: true }, want: "restore" },
    {
      name: "sibling write lock in ask mode",
      input: { ...idle, projectLocked: true, effectiveMode: " Ask " },
      want: "send",
    },
  ];
  for (const c of cases) {
    assert.equal(resolveQueueDrain(c.input), c.want, c.name);
  }
});

test("resolveLeasedComposerState locks input only while Team Lead works and hides Stop only for Team turns", () => {
  const cases = [
    {
      name: "idle member",
      input: { leadBusy: false, teamTurnActive: false, hasRunningWork: false, isBtw: false },
      want: { lockInput: false, canStop: false },
    },
    {
      name: "human turn on member while Team Lead idle",
      input: { leadBusy: false, teamTurnActive: false, hasRunningWork: true, isBtw: false },
      want: { lockInput: false, canStop: true },
    },
    {
      name: "human turn running while a Team send is queued behind it",
      input: { leadBusy: true, teamTurnActive: false, hasRunningWork: true, isBtw: false },
      want: { lockInput: true, canStop: true },
    },
    {
      name: "Team Lead turn running on member",
      input: { leadBusy: true, teamTurnActive: true, hasRunningWork: true, isBtw: false },
      want: { lockInput: true, canStop: false },
    },
    {
      name: "/btw side question while Team Lead works",
      input: { leadBusy: true, teamTurnActive: true, hasRunningWork: true, isBtw: true },
      want: { lockInput: false, canStop: false },
    },
  ];
  for (const c of cases) {
    assert.deepEqual(resolveLeasedComposerState(c.input), c.want, c.name);
  }
});

test("settings dialogs no longer lock This Chat scope for attached Team Members", () => {
  for (const file of ["dialogs.ts", "dialogs_models_modes.ts", "dialogs_prompts_hooks.ts"]) {
    const src = readFileSync(new URL(`../src/${file}`, import.meta.url), "utf8");
    assert.ok(!src.includes("leasedByTitle"), `${file} still references leasedByTitle`);
  }
});
