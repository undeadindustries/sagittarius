import assert from "node:assert/strict";
import test from "node:test";
import {
  HOST_VERSION_SKEW_CODE,
  binaryStatusOf,
  describeProvisionSource,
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
  assert.match(sum.headline, /devbox/);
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
  assert.match(sum.headline, /up to date/);
  assert.equal(sum.canInstall, false);
  assert.ok(sum.details.some((d) => d.includes("linux/amd64")));
  assert.ok(sum.details.some((d) => d.includes("/home/dev/.sagittarius/bin/sagittarius (v1.2.3)")));
});

test("describeTestResult offers Install for a missing installable binary", () => {
  const sum = describeTestResult(
    {
      ...base,
      binaryStatus: "missing",
      needsProvision: true,
      installable: true,
      provisionSource: "local-build:/Apps/Sagittarius.app/Contents/Resources/remote/sagittarius-linux-amd64",
    },
    "devbox",
  );
  assert.equal(sum.tone, "warning");
  assert.equal(sum.canInstall, true);
  assert.equal(sum.installLabel, "Install");
  assert.equal(sum.guidance, "");
  assert.ok(sum.details.some((d) => d.startsWith("Install source: the build bundled with this app")));
});

test("describeTestResult offers Update for a same-version rebuild", () => {
  const sum = describeTestResult(
    {
      ...base,
      binaryStatus: "outdated",
      needsProvision: true,
      installable: true,
      remoteBinaryPath: "/b",
      remoteVersion: "v1.2.3",
      provisionSource: "github-release",
    },
    "devbox",
  );
  assert.equal(sum.installLabel, "Update");
  assert.match(sum.headline, /different build of v1\.2\.3/);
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
  assert.match(sum.guidance, /make desktop-app/);
});

test("describeProvisionSource names each source", () => {
  assert.match(describeProvisionSource("github-release"), /GitHub release/);
  assert.match(describeProvisionSource("local:/tmp/sag"), /\/tmp\/sag/);
  assert.equal(describeProvisionSource(undefined), "");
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

test("skewPrompt offers Update and Keep for an outdated binary", () => {
  const p = skewPrompt(skewData, "Dev Server");
  assert.equal(p.title, "Update Sagittarius on Dev Server?");
  assert.equal(p.installLabel, "Update");
  assert.equal(p.allowKeep, true);
  assert.match(p.body, /v1\.2\.2/);
});

test("skewPrompt for a missing binary never offers Keep", () => {
  const p = skewPrompt({ ...skewData, reason: "missing", installable: false, provisionSource: "local-binary-required" }, "devbox");
  assert.equal(p.title, "Install Sagittarius on devbox?");
  assert.equal(p.installLabel, "");
  assert.equal(p.allowKeep, false);
  assert.match(p.body, /make desktop-app/);
});
