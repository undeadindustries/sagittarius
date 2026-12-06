import assert from "node:assert/strict";
import test from "node:test";
import {
  HOST_VERSION_SKEW_CODE,
  binaryStatusOf,
  describeTestResult,
  parseSkewError,
  skewPrompt,
} from "../src/remote_status.ts";

const base = {
  ok: true,
  os: "linux",
  arch: "amd64",
  home: "/home/dev",
  clientVersion: "v1.2.3",
};

test("binaryStatusOf prefers binaryStatus and falls back to needsProvision", () => {
  assert.equal(binaryStatusOf({ ...base, binaryStatus: "outdated" }), "outdated");
  assert.equal(binaryStatusOf({ ...base }), "current");
  assert.equal(binaryStatusOf({ ...base, needsProvision: true }), "missing");
  assert.equal(
    binaryStatusOf({ ...base, needsProvision: true, remoteBinaryPath: "/x" }),
    "outdated",
  );
});

test("describeTestResult reports an unreachable host as danger without install", () => {
  const sum = describeTestResult({ ok: false, error: "ssh: timeout" }, "devbox");
  assert.equal(sum.tone, "danger");
  assert.equal(sum.headline, "Could not connect to devbox.");
  assert.deepEqual(sum.details, ["ssh: timeout"]);
  assert.equal(sum.canInstall, false);
});

test("describeTestResult reports a current binary as success", () => {
  const sum = describeTestResult(
    {
      ...base,
      binaryStatus: "current",
      remoteBinaryPath: "/home/dev/.sagittarius/bin/sagittarius",
      remoteVersion: "v1.2.3",
    },
    "devbox",
  );
  assert.equal(sum.tone, "success");
  assert.equal(sum.headline, "Sagittarius is up to date on devbox.");
  assert.equal(sum.canInstall, false);
  assert.deepEqual(sum.details, []);
});

test("describeTestResult shows human-readable Install prompt for a missing binary", () => {
  const sum = describeTestResult(
    {
      ...base,
      binaryStatus: "missing",
      needsProvision: true,
      installable: true,
      provisionSource: "local-build:/Apps/Sagittarius.app/Contents/Resources/remote/sagittarius-linux-amd64",
    },
    "5090s",
  );
  assert.equal(sum.tone, "warning");
  assert.equal(sum.headline, "Sagittarius needs to be installed on remote 5090s.");
  assert.deepEqual(sum.details, []);
  assert.equal(sum.canInstall, true);
  assert.equal(sum.installLabel, "Install");
  assert.equal(sum.guidance, "");
});

test("describeTestResult shows human-readable Update prompt for an outdated binary", () => {
  const sum = describeTestResult(
    {
      ...base,
      binaryStatus: "outdated",
      needsProvision: true,
      installable: true,
      remoteBinaryPath: "/usr/local/bin/sagittarius",
      remoteVersion: "v0.29.7",
      provisionSource: "github-release",
    },
    "5090s",
  );
  assert.equal(sum.tone, "warning");
  assert.equal(sum.headline, "5090s's version of Sagittarius must be updated.");
  assert.deepEqual(sum.details, []);
  assert.equal(sum.canInstall, true);
  assert.equal(sum.installLabel, "Update");
  assert.equal(sum.guidance, "");
});

test("describeTestResult explains how to fix a dev build with no companion binary", () => {
  const sum = describeTestResult(
    {
      ...base,
      clientVersion: "v1.2.3-4-gabc",
      binaryStatus: "missing",
      needsProvision: true,
      installable: false,
      provisionSource: "local-binary-required",
    },
    "devbox",
  );
  assert.equal(sum.canInstall, false);
  assert.equal(sum.headline, "Sagittarius needs to be installed on remote devbox.");
  assert.match(sum.guidance, /make desktop-app/);
});

const skewData = {
  hostId: "devbox",
  reason: "outdated",
  remoteVersion: "v1.2.2",
  clientVersion: "v1.2.3",
  os: "linux",
  arch: "arm64",
  provisionSource: "github-release",
  installable: true,
};

test("parseSkewError reads Wails errors with an object or string cause", () => {
  const rpcErr = { code: HOST_VERSION_SKEW_CODE, message: "skew", data: skewData };
  const objErr = Object.assign(new Error("skew"), { cause: rpcErr });
  assert.deepEqual(parseSkewError(objErr), skewData);
  const strErr = Object.assign(new Error("skew"), { cause: JSON.stringify(rpcErr) });
  assert.deepEqual(parseSkewError(strErr), skewData);
});

test("parseSkewError ignores other errors", () => {
  assert.equal(parseSkewError(new Error("boom")), null);
  assert.equal(parseSkewError("boom"), null);
  assert.equal(parseSkewError(null), null);
  const other = Object.assign(new Error("x"), { cause: { code: -32603, data: skewData } });
  assert.equal(parseSkewError(other), null);
  const noData = Object.assign(new Error("x"), { cause: { code: HOST_VERSION_SKEW_CODE } });
  assert.equal(parseSkewError(noData), null);
});

test("skewPrompt offers Update for an outdated binary with human-readable copy", () => {
  const p = skewPrompt(skewData, "Dev Server");
  assert.equal(p.title, "Update Sagittarius");
  assert.equal(p.body, "Dev Server's version of Sagittarius must be updated.");
  assert.equal(p.installLabel, "Update");
});

test("skewPrompt offers Install for a missing binary and appends guidance when not installable", () => {
  const installable = skewPrompt({ ...skewData, reason: "missing", installable: true }, "devbox");
  assert.equal(installable.title, "Install Sagittarius");
  assert.equal(installable.body, "Sagittarius needs to be installed on remote devbox.");
  assert.equal(installable.installLabel, "Install");

  const blocked = skewPrompt(
    { ...skewData, reason: "missing", installable: false, provisionSource: "local-binary-required" },
    "devbox",
  );
  assert.equal(blocked.title, "Install Sagittarius");
  assert.equal(blocked.installLabel, "");
  assert.match(blocked.body, /Sagittarius needs to be installed on remote devbox\./);
  assert.match(blocked.body, /make desktop-app/);
});
