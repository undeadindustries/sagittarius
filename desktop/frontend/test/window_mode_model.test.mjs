import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import {
  computeWindowTitle,
  filterProjectsForWindow,
  hasPendingSessionCreationAction,
  isWindowTargetedEventForSelf,
  parseWindowNameFromSearch,
  rebindScopedWindowSpecRoot,
  shellWindowModeAttr,
} from "../src/window_mode_model.ts";

const PROJECTS = [
  { root: "/repo/alpha", sessions: 2 },
  { root: "/repo/beta", sessions: 1 },
  { root: "/srv/app", hostId: "box1", sessions: 3 },
];

test("shellWindowModeAttr normalizes missing or unknown specs to all", () => {
  assert.equal(shellWindowModeAttr(undefined), "all");
  assert.equal(shellWindowModeAttr({ name: "main", kind: "all" }), "all");
  assert.equal(shellWindowModeAttr({ name: "win-1", kind: "project", root: "/repo/alpha" }), "project");
  assert.equal(shellWindowModeAttr({ name: "win-2", kind: "chat", root: "/repo/alpha", sessionId: "s1" }), "chat");
});

test("filterProjectsForWindow scopes project windows and empties chat windows", () => {
  assert.equal(filterProjectsForWindow(PROJECTS, { name: "main", kind: "all" }).length, 3);

  const localProj = filterProjectsForWindow(PROJECTS, {
    name: "win-1",
    kind: "project",
    root: "/repo/beta",
  });
  assert.deepEqual(localProj.map((p) => p.root), ["/repo/beta"]);

  const remoteProj = filterProjectsForWindow(PROJECTS, {
    name: "win-2",
    kind: "project",
    hostId: "box1",
    root: "/srv/app",
  });
  assert.equal(remoteProj.length, 1);
  assert.equal(remoteProj[0]?.hostId, "box1");

  const syntheticProj = filterProjectsForWindow(PROJECTS, {
    name: "win-3",
    kind: "project",
    root: "/repo/new-folder",
  });
  assert.deepEqual(syntheticProj, [{ root: "/repo/new-folder", sessions: 0 }]);

  assert.deepEqual(
    filterProjectsForWindow(PROJECTS, {
      name: "win-4",
      kind: "chat",
      root: "/repo/alpha",
      sessionId: "s1",
    }),
    [],
  );
});

test("computeWindowTitle formats titles cleanly for all, project, and chat windows", () => {
  assert.equal(computeWindowTitle({ name: "main", kind: "all" }, "", ""), "Sagittarius");
  assert.equal(computeWindowTitle({ name: "main", kind: "all" }, "alpha", "Debug"), "alpha — Sagittarius");
  assert.equal(
    computeWindowTitle({ name: "win-1", kind: "project", root: "/repo/alpha" }, "alpha", "Debug"),
    "alpha — Sagittarius",
  );
  assert.equal(
    computeWindowTitle({ name: "win-2", kind: "chat", root: "/repo/alpha", sessionId: "s1" }, "alpha", "Fix race"),
    "Fix race · alpha — Sagittarius",
  );
});

test("styles.css hides left sidebar in chat mode and reserves macOS traffic-light padding", () => {
  const css = fs.readFileSync(path.resolve("src/styles.css"), "utf8");
  assert.match(css, /\.sag-shell\[data-window-mode="chat"\]\s*>\s*\.sag-sidebar\s*\{[^}]*display:\s*none/s);
  assert.match(css, /\.sag-shell\[data-window-mode="chat"\]\s+\.sag-topbar\s*\{[^}]*padding-left:\s*5rem/s);
});

test("parseWindowNameFromSearch extracts trimmed window query parameter", () => {
  assert.equal(parseWindowNameFromSearch(""), "");
  assert.equal(parseWindowNameFromSearch("?"), "");
  assert.equal(parseWindowNameFromSearch("?other=main"), "");
  assert.equal(parseWindowNameFromSearch("?window=win-1"), "win-1");
  assert.equal(parseWindowNameFromSearch("?foo=1&window=%20win-2%20"), "win-2");
});

test("hasPendingSessionCreationAction detects explicit session-creating menu actions", () => {
  assert.equal(hasPendingSessionCreationAction(undefined), false);
  assert.equal(hasPendingSessionCreationAction([]), false);
  assert.equal(hasPendingSessionCreationAction(["focus-files", "command-palette"]), false);
  assert.equal(hasPendingSessionCreationAction(["new-session"]), true);
  assert.equal(hasPendingSessionCreationAction(["focus-files", "new-temp-session"]), true);
  assert.equal(hasPendingSessionCreationAction(["new-general-session"]), true);
  assert.equal(hasPendingSessionCreationAction(["new-temp-general-session"]), true);
});

test("rebindScopedWindowSpecRoot updates canonical symlink roots on scoped windows only", () => {
  const allSpec = { name: "main", kind: "all" };
  assert.equal(rebindScopedWindowSpecRoot(allSpec, "/private/tmp/repo"), allSpec);

  const projSpec = { name: "win-1", kind: "project", root: "/tmp/repo-link" };
  const reboundProj = rebindScopedWindowSpecRoot(projSpec, "/private/tmp/repo");
  assert.deepEqual(reboundProj, {
    name: "win-1",
    kind: "project",
    root: "/private/tmp/repo",
  });
  assert.equal(rebindScopedWindowSpecRoot(reboundProj, "/private/tmp/repo"), reboundProj);

  const chatSpec = {
    name: "win-2",
    kind: "chat",
    root: "/tmp/repo-link",
    sessionId: "s-42",
  };
  assert.deepEqual(rebindScopedWindowSpecRoot(chatSpec, "/private/tmp/repo", "spark1"), {
    name: "win-2",
    kind: "chat",
    root: "/private/tmp/repo",
    hostId: "spark1",
    sessionId: "s-42",
  });
});

test("workspace initial project launch resumes latest chat and rpc binds window hint", () => {
  const wsSrc = fs.readFileSync(path.resolve("src/workspace.ts"), "utf8");
  assert.match(
    wsSrc,
    /openAndSelectProject\(launch\.workDir,\s*launch\.hostId\s*\?\?\s*"",\s*\{\s*preferLatest:\s*true,\s*rebindWindowRoot:\s*this\.windowSpec\.kind\s*===\s*"project"/s,
  );
  const rpcSrc = fs.readFileSync(path.resolve("src/rpc.ts"), "utf8");
  assert.match(rpcSrc, /invoke<BootstrapResult>\(\s*"BootstrapWindow",\s*WINDOW_NAME_HINT/s);
});

test("isWindowTargetedEventForSelf isolates per-window events while permitting app broadcasts", () => {
  assert.equal(isWindowTargetedEventForSelf("win-1", "win-1"), true);
  assert.equal(isWindowTargetedEventForSelf("win-1", "main"), false);
  assert.equal(isWindowTargetedEventForSelf("main", "win-2"), false);
  assert.equal(isWindowTargetedEventForSelf("win-1", undefined), true);
  assert.equal(isWindowTargetedEventForSelf("win-1", ""), true);
  assert.equal(isWindowTargetedEventForSelf("", "win-1"), true);
});

test("chat drawer CSS and native windowManager per-window event dispatch stay aligned", () => {
  const css = fs.readFileSync(path.resolve("src/styles.css"), "utf8");
  assert.match(
    css,
    /\.sag-shell\[data-window-mode="chat"\]\[data-pane="drawer"\][^{]*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\)\s+44px/s,
  );
  const wmSrc = fs.readFileSync(path.resolve("../window_manager.go"), "utf8");
  assert.match(wmSrc, /func \(wm \*windowManager\) EmitWindowEvent\([^)]*\)\s*\{[^}]*w\.DispatchWailsEvent\(&application\.CustomEvent\{/s);
  assert.doesNotMatch(wmSrc, /w\.EmitEvent\(/);
});
