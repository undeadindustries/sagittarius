import assert from "node:assert/strict";
import test from "node:test";
import {
  HOST_VERSION_SKEW_CODE,
  PERMISSION_DENIED_CODE,
  binaryStatusOf,
  describeProvisionOutcome,
  describeTestResult,
  extractPermissionDeniedInfo,
  isValidPosixUsername,
  parseSkewError,
  skewPrompt,
} from "../src/remote_status.ts";
import {
  activateTurn,
  applyDaemonEvent,
  createSessionState,
  resolveWorkingIndicator,
} from "../src/state.ts";
import { parseSudoSlashOp } from "../src/workspace.ts";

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

test("describeTestResult reports a current binary as success with platform, version, and binary path", () => {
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
  assert.deepEqual(sum.details, [
    "linux/amd64 · v1.2.3",
    "/home/dev/.sagittarius/bin/sagittarius",
  ]);
});

test("describeTestResult omits missing metadata on a current binary", () => {
  const minimal = describeTestResult({ ok: true, binaryStatus: "current" }, "devbox");
  assert.equal(minimal.tone, "success");
  assert.deepEqual(minimal.details, []);

  const osOnly = describeTestResult(
    { ok: true, binaryStatus: "current", os: "darwin", arch: "arm64" },
    "mac-mini",
  );
  assert.deepEqual(osOnly.details, ["darwin/arm64"]);

  const versionOnly = describeTestResult(
    { ok: true, binaryStatus: "current", remoteVersion: "v1.2.3" },
    "devbox",
  );
  assert.deepEqual(versionOnly.details, ["v1.2.3"]);
});

test("describeProvisionOutcome returns status-specific copy for install, update, downgrade, and sync", () => {
  assert.deepEqual(describeProvisionOutcome("missing", "devbox"), {
    inProgressText: "Installing Sagittarius on devbox...",
    successNote: "Installed Sagittarius on devbox.",
    errorPrefix: "Install",
  });
  assert.deepEqual(describeProvisionOutcome(undefined, "devbox"), {
    inProgressText: "Installing Sagittarius on devbox...",
    successNote: "Installed Sagittarius on devbox.",
    errorPrefix: "Install",
  });
  assert.deepEqual(describeProvisionOutcome("outdated", "gpu-box"), {
    inProgressText: "Updating Sagittarius on gpu-box...",
    successNote: "Updated Sagittarius on gpu-box.",
    errorPrefix: "Update",
  });
  assert.deepEqual(describeProvisionOutcome("newer", "build-box"), {
    inProgressText: "Downgrading Sagittarius on build-box...",
    successNote: "Downgraded Sagittarius on build-box.",
    errorPrefix: "Downgrade",
  });
  assert.deepEqual(describeProvisionOutcome("mismatch", "build-box"), {
    inProgressText: "Syncing Sagittarius on build-box...",
    successNote: "Synced Sagittarius on build-box.",
    errorPrefix: "Sync",
  });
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
  assert.equal(
    sum.headline,
    "5090s is running an older version of Sagittarius (v0.29.7 vs local v1.2.3).",
  );
  assert.deepEqual(sum.details, []);
  assert.equal(sum.canInstall, true);
  assert.equal(sum.installLabel, "Update");
  assert.equal(sum.guidance, "");
});

test("describeTestResult warns without calling Update when remote is newer", () => {
  const sum = describeTestResult(
    {
      ...base,
      binaryStatus: "newer",
      needsProvision: true,
      installable: true,
      remoteBinaryPath: "/home/dev/.sagittarius/bin/sagittarius",
      remoteVersion: "v1.3.0",
      provisionSource: "github-release",
    },
    "spark1",
  );
  assert.equal(sum.tone, "warning");
  assert.equal(
    sum.headline,
    "spark1 is running a newer version of Sagittarius (v1.3.0 vs local v1.2.3). Update Sagittarius on this machine instead.",
  );
  assert.equal(sum.canInstall, true);
  assert.equal(sum.installLabel, "Downgrade Remote");
});

test("describeTestResult offers Sync to Local Build for dev build mismatches", () => {
  const sum = describeTestResult(
    {
      ...base,
      binaryStatus: "mismatch",
      needsProvision: true,
      installable: true,
      remoteBinaryPath: "/home/dev/.sagittarius/bin/sagittarius",
      remoteVersion: "v1.2.3",
      provisionSource: "local-build:/tmp/sagittarius",
    },
    "spark1",
  );
  assert.equal(sum.tone, "warning");
  assert.equal(sum.headline, "spark1 is running a different build of Sagittarius (v1.2.3).");
  assert.equal(sum.installLabel, "Sync to Local Build");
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
  assert.equal(
    p.body,
    "Dev Server is running an older version of Sagittarius (v1.2.2 vs local v1.2.3).",
  );
  assert.equal(p.installLabel, "Update");
  assert.equal(p.canAcceptSkew, true);
  assert.equal(p.installIsDestructive, false);
});

test("skewPrompt treats newer remote as non-update with Connect Anyway primary", () => {
  const p = skewPrompt(
    { ...skewData, reason: "newer", remoteVersion: "v1.3.0", clientVersion: "v1.2.3" },
    "spark1",
  );
  assert.equal(p.title, "Remote Sagittarius Is Newer");
  assert.equal(
    p.body,
    "spark1 is running a newer version of Sagittarius (v1.3.0 vs local v1.2.3). Update Sagittarius on this machine instead.",
  );
  assert.equal(p.installLabel, "Downgrade Remote");
  assert.equal(p.canAcceptSkew, true);
  assert.equal(p.installIsDestructive, true);
});

test("skewPrompt offers Install for a missing binary and appends guidance when not installable", () => {
  const installable = skewPrompt({ ...skewData, reason: "missing", installable: true }, "devbox");
  assert.equal(installable.title, "Install Sagittarius");
  assert.equal(installable.body, "Sagittarius needs to be installed on remote devbox.");
  assert.equal(installable.installLabel, "Install");
  assert.equal(installable.canAcceptSkew, false);
  assert.equal(installable.installIsDestructive, false);

  const blocked = skewPrompt(
    { ...skewData, reason: "missing", installable: false, provisionSource: "local-binary-required" },
    "devbox",
  );
  assert.equal(blocked.title, "Install Sagittarius");
  assert.equal(blocked.installLabel, "");
  assert.match(blocked.body, /Sagittarius needs to be installed on remote devbox\./);
  assert.match(blocked.body, /make desktop-app/);
});

test("findExistingHostForAlias matches configured hosts by id or ssh destination", async () => {
  const { findExistingHostForAlias } = await import("../src/remote_status.ts");
  const hosts = [
    { id: "spark1", ssh: "rob@spark1.local" },
    { id: "gpu-box", ssh: "5090s" },
  ];
  assert.equal(findExistingHostForAlias("spark1", hosts)?.id, "spark1");
  assert.equal(findExistingHostForAlias("5090s", hosts)?.id, "gpu-box");
  assert.equal(findExistingHostForAlias("rob@spark1.local", hosts)?.id, "spark1");
  assert.equal(findExistingHostForAlias("brand-new", hosts), undefined);
  assert.equal(findExistingHostForAlias("   ", hosts), undefined);
});

test("resolveWorkingIndicator shows Reconnecting to <endpoint> during idle, pending, and mid-turn SSH reconnects and Cannot reach on failure", () => {
  const st = createSessionState({
    sessionId: "sess-ssh-1",
    root: "/srv/app",
    hostId: "gpu-host",
    mode: "agent",
    status: {
      mode: "agent",
      hostId: "gpu-host",
      hostState: "ready",
    },
    latestSeq: 1,
  });

  // Idle and ready -> hidden.
  assert.equal(resolveWorkingIndicator(st, "GPU Box", 10_000).visible, false);

  // Idle drop enters reconnecting -> shows spinning "Reconnecting to GPU Box…".
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "reconnecting",
  });
  st.hostReconnectStartedAtMs = 10_000;
  const idleReconn = resolveWorkingIndicator(st, "GPU Box", 13_400);
  assert.deepEqual(idleReconn, {
    visible: true,
    spinning: true,
    isError: false,
    text: "Reconnecting to GPU Box… (3s)",
  });

  // Background reconnect recovers -> disappears quietly.
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "ready",
  });
  assert.equal(resolveWorkingIndicator(st, "GPU Box", 14_000).visible, false);

  // Idle reconnect fails (reconnecting -> down) -> quiet non-spinning "Cannot reach GPU Box".
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "reconnecting",
  });
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "down",
    text: "connection refused",
  });
  const idleDown = resolveWorkingIndicator(st, "GPU Box", 20_000);
  assert.deepEqual(idleDown, {
    visible: true,
    spinning: false,
    isError: true,
    text: "Cannot reach GPU Box",
  });

  // Sending a prompt while reconnecting shows Reconnecting with Esc hint even if a tool card is running.
  activateTurn(st, "turn-1", 25_000);
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "reconnecting",
  });
  st.hostReconnectStartedAtMs = 25_000;
  st.items.push({
    kind: "tool",
    id: "tc-1",
    turnId: "turn-1",
    tool: {
      id: "tc-1",
      toolName: "run_shell_command",
      displayName: "Shell",
      mcpServer: "",
      badge: "",
      summary: "uptime",
      liveStatus: "",
      state: "running",
      output: "",
      outputRev: 0,
      resultText: "",
      diff: "",
      isShell: true,
      isSubagent: false,
    },
  });
  const midToolReconn = resolveWorkingIndicator(st, "GPU Box", 27_200);
  assert.deepEqual(midToolReconn, {
    visible: true,
    spinning: true,
    isError: false,
    text: "Reconnecting to GPU Box… (2s · Esc to stop)",
  });

  // Once reconnected while tool still runs, normal suppression resumes.
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "ready",
  });
  assert.equal(resolveWorkingIndicator(st, "GPU Box", 28_000).visible, false);

  // If a turn fails with an error event while down, workingEl stays hidden (no duplicate below transcript error card).
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "reconnecting",
  });
  applyDaemonEvent(st, {
    type: "remote_state",
    sessionId: "sess-ssh-1",
    hostId: "gpu-host",
    hostState: "down",
  });
  applyDaemonEvent(st, {
    type: "error",
    sessionId: "sess-ssh-1",
    turnId: "turn-1",
    text: "Cannot reach GPU Box: connection refused",
  });
  applyDaemonEvent(st, {
    type: "turn_done",
    sessionId: "sess-ssh-1",
    turnId: "turn-1",
  });
  assert.equal(resolveWorkingIndicator(st, "GPU Box", 30_000).visible, false);
});

test("extractPermissionDeniedInfo parses structured PermissionErrorData and plain permission errors", () => {
  // Structured object cause
  const structuredObj = Object.assign(new Error("permission denied"), {
    cause: {
      code: PERMISSION_DENIED_CODE,
      message: "open /var/www: permission denied",
      data: {
        kind: "permission",
        path: "/var/www/index.php",
        suggestedUser: "www-data",
        root: "/var/www",
        hostId: "web-1",
      },
    },
  });
  assert.deepEqual(extractPermissionDeniedInfo(structuredObj), {
    kind: "permission",
    path: "/var/www/index.php",
    suggestedUser: "www-data",
    root: "/var/www",
    hostId: "web-1",
  });

  // Structured JSON-string cause (Wails transport shape)
  const structuredStr = Object.assign(new Error("denied"), {
    cause: JSON.stringify({
      code: PERMISSION_DENIED_CODE,
      message: "denied",
      data: { kind: "permission", suggestedUser: "nginx", root: "/srv/site" },
    }),
  });
  assert.deepEqual(extractPermissionDeniedInfo(structuredStr), {
    kind: "permission",
    suggestedUser: "nginx",
    root: "/srv/site",
  });

  // Plain text / Error patterns
  assert.deepEqual(extractPermissionDeniedInfo(new Error("mkdir /var/www/.sagittarius: permission denied")), {
    kind: "permission",
  });
  assert.deepEqual(extractPermissionDeniedInfo("EACCES: cannot open file"), {
    kind: "permission",
  });
  assert.deepEqual(extractPermissionDeniedInfo(new Error("operation failed: EPERM")), {
    kind: "permission",
  });

  // Unrelated errors return null
  assert.equal(extractPermissionDeniedInfo(new Error("network timeout")), null);
  assert.equal(extractPermissionDeniedInfo("file not found"), null);
  assert.equal(extractPermissionDeniedInfo(null), null);
});

test("isValidPosixUsername enforces POSIX username rules", () => {
  assert.equal(isValidPosixUsername("www-data"), true);
  assert.equal(isValidPosixUsername("_apt"), true);
  assert.equal(isValidPosixUsername("a"), true);
  assert.equal(isValidPosixUsername("a".repeat(32)), true);
  assert.equal(isValidPosixUsername(""), false);
  assert.equal(isValidPosixUsername("Root"), false);
  assert.equal(isValidPosixUsername("0user"), false);
  assert.equal(isValidPosixUsername("-flag"), false);
  assert.equal(isValidPosixUsername("a".repeat(33)), false);
  assert.equal(isValidPosixUsername("user;id"), false);
});

test("parseSudoSlashOp routes /sudo, /sudo status, /sudo off, and /sudo <user> cleanly", () => {
  assert.deepEqual(parseSudoSlashOp("sudo", ""), { kind: "modal" });
  assert.deepEqual(parseSudoSlashOp("sudo status", ""), { kind: "status" });
  assert.deepEqual(parseSudoSlashOp("sudo", "status"), { kind: "status" });
  assert.deepEqual(parseSudoSlashOp("sudo", "STATUS"), { kind: "status" });
  assert.deepEqual(parseSudoSlashOp("sudo off", ""), { kind: "off" });
  assert.deepEqual(parseSudoSlashOp("sudo", "off"), { kind: "off" });
  assert.deepEqual(parseSudoSlashOp("sudo", "clear"), { kind: "off" });
  assert.deepEqual(parseSudoSlashOp("sudo", "www-data"), { kind: "set", user: "www-data" });
  assert.deepEqual(parseSudoSlashOp("sudo", "Root"), { kind: "set", user: "Root" });
  assert.deepEqual(parseSudoSlashOp("sudo", "www-data extra"), { kind: "usage" });
  assert.deepEqual(parseSudoSlashOp("sudo off", "extra"), { kind: "usage" });
  assert.deepEqual(parseSudoSlashOp("sudo status", "extra"), { kind: "usage" });
  assert.equal(parseSudoSlashOp("mode", "plan"), null);
  assert.equal(parseSudoSlashOp("help", ""), null);
});
