import assert from "node:assert/strict";
import test from "node:test";
import {
  filterGitBranches,
  formatAheadBehindBadge,
  formatRelativeCommitTime,
  validateBranchNameInput,
} from "../src/branch_picker_model.ts";

const SAMPLE_BRANCHES = [
  { name: "main", current: true, upstream: "origin/main", ahead: 1, lastCommitUnix: 1000, commitSubject: "Merge release" },
  { name: "feat/ui-polish", upstream: "origin/feat/ui-polish", lastCommitUnix: 900, commitSubject: "Polish sidebar" },
  { name: "reloaded-mode", lastCommitUnix: 800, commitSubject: "Disassembly work" },
  { name: "origin/main", remote: "origin", lastCommitUnix: 990, commitSubject: "Merge release" },
  { name: "origin/feat/ui-polish", remote: "origin", lastCommitUnix: 900, commitSubject: "Polish sidebar" },
  { name: "origin/remote-only", remote: "origin", lastCommitUnix: 950, commitSubject: "Add remote feature" },
];

test("filterGitBranches deduplicates tracked remote upstreams and pins historical chat branch", () => {
  const res = filterGitBranches(SAMPLE_BRANCHES, "", "reloaded-mode");
  assert.deepEqual(
    res.local.map((b) => b.name),
    ["main", "reloaded-mode", "feat/ui-polish"],
  );
  assert.equal(res.pinnedHistoricalBranch, "reloaded-mode");
  assert.deepEqual(
    res.remote.map((b) => b.name),
    ["origin/remote-only"],
  );
  assert.equal(res.totalLocal, 3);
  assert.equal(res.totalRemote, 1);
});

test("filterGitBranches does not pin preferredBranch when it is already current", () => {
  const res = filterGitBranches(SAMPLE_BRANCHES, "", "main");
  assert.equal(res.pinnedHistoricalBranch, "");
  assert.equal(res.local[0]?.name, "main");
});

test("filterGitBranches filters case-insensitively by branch name or commit subject", () => {
  const byName = filterGitBranches(SAMPLE_BRANCHES, "REMOTE-ONLY");
  assert.equal(byName.local.length, 0);
  assert.deepEqual(byName.remote.map((b) => b.name), ["origin/remote-only"]);

  const bySubject = filterGitBranches(SAMPLE_BRANCHES, "disassembly");
  assert.deepEqual(bySubject.local.map((b) => b.name), ["reloaded-mode"]);
});

test("validateBranchNameInput enforces Git refname rules and rejects duplicates", () => {
  assert.equal(validateBranchNameInput("feat/git-switcher_2", ["main"]).valid, true);
  assert.equal(validateBranchNameInput("  feat/trimmed  ", ["main"]).normalized, "feat/trimmed");

  for (const bad of [
    "",
    "   ",
    "-f",
    "--force",
    "HEAD",
    "@",
    "a..b",
    "a@{1}",
    "with space",
    "bad~1",
    "bad^2",
    "bad:colon",
    "bad*glob",
    "/leading",
    "trailing/",
    "double//slash",
    "feat/.dot",
    "feat/dot.",
    "feat/foo.lock",
  ]) {
    const r = validateBranchNameInput(bad, ["main"]);
    assert.equal(r.valid, false, `expected '${bad}' to be rejected`);
  }

  const dup = validateBranchNameInput("main", ["main", "dev"]);
  assert.equal(dup.valid, false);
  assert.match(dup.error ?? "", /already exists/i);
});

test("formatAheadBehindBadge and formatRelativeCommitTime format compact badges", () => {
  assert.equal(formatAheadBehindBadge(0, 0), "");
  assert.equal(formatAheadBehindBadge(2, 0), "↑2");
  assert.equal(formatAheadBehindBadge(0, 3), "↓3");
  assert.equal(formatAheadBehindBadge(2, 3), "↑2 ↓3");

  const nowMs = Date.parse("2026-12-14T12:00:00Z");
  const nowSec = Math.floor(nowMs / 1000);
  assert.equal(formatRelativeCommitTime(nowSec - 20, nowMs), "now");
  assert.equal(formatRelativeCommitTime(nowSec - 300, nowMs), "5m");
  assert.equal(formatRelativeCommitTime(nowSec - 7200, nowMs), "2h");
  assert.equal(formatRelativeCommitTime(nowSec - 86400 * 4, nowMs), "4d");
  assert.equal(formatRelativeCommitTime(0, nowMs), "");
});
