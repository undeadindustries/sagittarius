import assert from "node:assert/strict";
import test from "node:test";
import {
  buildSudoUpdateCommand,
  canRunSudoUpdateInTerminal,
  shellQuotePosix,
} from "../src/update_sudo.ts";

test("shellQuotePosix leaves safe bare paths unquoted and safely quotes special chars", () => {
  assert.equal(shellQuotePosix("/usr/local/bin/sagittarius"), "/usr/local/bin/sagittarius");
  assert.equal(shellQuotePosix("/opt/my tools/sagittarius"), "'/opt/my tools/sagittarius'");
  assert.equal(shellQuotePosix("/opt/o'brien/sagittarius"), "'/opt/o'\\''brien/sagittarius'");
});

test("buildSudoUpdateCommand validates target paths strictly", () => {
  assert.equal(
    buildSudoUpdateCommand("/usr/local/bin/sagittarius"),
    "sudo -- /usr/local/bin/sagittarius --self-update",
  );
  assert.equal(
    buildSudoUpdateCommand("/opt/my dir/sagittarius"),
    "sudo -- '/opt/my dir/sagittarius' --self-update",
  );
  assert.equal(buildSudoUpdateCommand(""), null);
  assert.equal(buildSudoUpdateCommand("sagittarius"), null);
  assert.equal(buildSudoUpdateCommand("/bin/sh"), null);
  assert.equal(buildSudoUpdateCommand("/usr/local/bin/sagittarius\nrm -rf /"), null);
  assert.equal(
    buildSudoUpdateCommand("/Applications/Sagittarius.app/Contents/Helpers/sagittarius"),
    null,
  );
});

test("canRunSudoUpdateInTerminal matches host locality and platform safely", () => {
  const localInfo = {
    dir: "/usr/local/bin",
    targetPath: "/usr/local/bin/sagittarius",
    version: "v0.30.2",
  };
  const remoteInfo = { ...localInfo, remote: true };

  assert.equal(
    canRunSudoUpdateInTerminal(localInfo, {
      workspaceRoot: "/Users/alice/proj",
      workspaceHostId: "",
      hostIsWindows: false,
    }),
    true,
  );
  assert.equal(
    canRunSudoUpdateInTerminal(localInfo, {
      workspaceRoot: "/srv/app",
      workspaceHostId: "prod-ssh",
      hostIsWindows: false,
    }),
    false,
  );
  assert.equal(
    canRunSudoUpdateInTerminal(remoteInfo, {
      workspaceRoot: "/srv/app",
      workspaceHostId: "prod-ssh",
      hostIsWindows: false,
    }),
    true,
  );
  assert.equal(
    canRunSudoUpdateInTerminal(remoteInfo, {
      workspaceRoot: "/Users/alice/proj",
      workspaceHostId: "",
      hostIsWindows: false,
    }),
    false,
  );
  assert.equal(
    canRunSudoUpdateInTerminal(localInfo, {
      workspaceRoot: "C:\\proj",
      workspaceHostId: "",
      hostIsWindows: true,
    }),
    false,
  );
  assert.equal(
    canRunSudoUpdateInTerminal(localInfo, {
      workspaceRoot: "",
      workspaceHostId: "",
      hostIsWindows: false,
    }),
    false,
  );
});
