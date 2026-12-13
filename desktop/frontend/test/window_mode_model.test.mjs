import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import {
  computeWindowTitle,
  filterProjectsForWindow,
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
