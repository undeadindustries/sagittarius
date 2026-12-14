import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { fileURLToPath } from "node:url";
import * as esbuild from "esbuild";
import { shouldShowContentColumn } from "../src/panel_layout.ts";
import {
  FILES_TAB_ID,
  PanelTabStore,
  btwTabId,
  buildBreadcrumbs,
  fileTabId,
  parseBtwTabId,
  planTabId,
} from "../src/panel_tabs.ts";
import {
  DEFAULT_SIDE_QUESTION_TITLE,
  SIDE_QUESTION_TITLE_MAX_CHARS,
  deriveSideQuestionTitle,
  extractLatestSideQuestionAnswer,
  formatQuotedSelectionForBtw,
  formatWorkedForSummary,
  groupSideQuestionTurns,
} from "../src/side_question_model.ts";
import { handleSideQuestionRootKeydown } from "../src/side_question_tab.ts";
import {
  classifySlashBehavior,
  decodeComposerDraftText,
  encodeComposerDraftText,
  iconKindForCommand,
  popupItemToChip,
  rankSlashPopupItems,
} from "../src/slash_chips_model.ts";

test("deriveSideQuestionTitle extracts concise first line and falls back cleanly", () => {
  assert.equal(deriveSideQuestionTitle(""), DEFAULT_SIDE_QUESTION_TITLE);
  assert.equal(deriveSideQuestionTitle("   \n\t\n  "), DEFAULT_SIDE_QUESTION_TITLE);
  assert.equal(
    deriveSideQuestionTitle("Where is the retry loop defined?\nMore details here."),
    "Where is the retry loop defined?",
  );
  assert.equal(
    deriveSideQuestionTitle("\n  >   How does   auth work?  \nsecond line"),
    "How does auth work?",
  );

  const longQuestion =
    "Can you explain why the WebSocket reconnect backoff resets to zero after a half-open socket timeout?";
  const title = deriveSideQuestionTitle(longQuestion);
  assert.ok(title.length <= SIDE_QUESTION_TITLE_MAX_CHARS, `title too long: ${title.length}`);
  assert.ok(title.endsWith("…"), `expected ellipsis: ${title}`);
});

test("formatWorkedForSummary formats elapsed time and grouped tool counts", () => {
  assert.equal(formatWorkedForSummary(0, []), "Worked for 0s");
  assert.equal(formatWorkedForSummary(450, []), "Worked for <1s");
  assert.equal(formatWorkedForSummary(2000, []), "Worked for 2s");
  assert.equal(formatWorkedForSummary(120_000, []), "Worked for 2m");
  assert.equal(formatWorkedForSummary(72_000, []), "Worked for 1m 12s");

  assert.equal(
    formatWorkedForSummary(1500, ["read_file"]),
    "Worked for 2s · Called 1 tool (1 Read file)",
  );
  assert.equal(
    formatWorkedForSummary(3000, ["read_file", "read_file", "read_file", "run_shell_command"]),
    "Worked for 3s · Called 4 tools (3 Read file, 1 Shell)",
  );
  assert.equal(
    formatWorkedForSummary(3000, ["Read file", "Read file", "Run shell"]),
    "Worked for 3s · Called 3 tools (2 Read file, 1 Run shell)",
  );
});

test("formatQuotedSelectionForBtw trims, collapses excess blank lines, and caps length", () => {
  assert.equal(formatQuotedSelectionForBtw("   \n\r\n  "), "");
  assert.equal(
    formatQuotedSelectionForBtw("  line 1\r\n\r\n\r\n\r\nline 2  "),
    "line 1\n\nline 2",
  );
  const longText = "a".repeat(120);
  const capped = formatQuotedSelectionForBtw(longText, 40);
  assert.equal(capped.length, 40);
  assert.ok(capped.endsWith("…"));
});

test("extractLatestSideQuestionAnswer returns full markdown of most recent assistant reply", () => {
  const items = [
    { kind: "user", id: "u1", text: "First?", imageCount: 0 },
    { kind: "assistant", id: "a1", turnId: "t1", reasoning: "", text: "First **answer**." },
    { kind: "user", id: "u2", text: "Second?", imageCount: 0 },
    { kind: "assistant", id: "a2", turnId: "t2", reasoning: "thinking", text: "## Second\n\n- item" },
    { kind: "assistant", id: "a3", turnId: "t3", reasoning: "only thinking", text: "   " },
  ];
  assert.equal(extractLatestSideQuestionAnswer(items), "## Second\n\n- item");
  assert.equal(extractLatestSideQuestionAnswer([]), "");
});

test("groupSideQuestionTurns groups consecutive user, tools, reasoning, and assistant items", () => {
  const mkTool = (id, turnId, toolName, displayName) => ({
    kind: "tool",
    id,
    turnId,
    tool: {
      id,
      toolName,
      displayName,
      mcpServer: "",
      badge: "",
      summary: "summary",
      liveStatus: "",
      state: "done",
      output: "",
      outputRev: 0,
      resultText: "",
      diff: "",
      isShell: false,
      isSubagent: false,
    },
  });

  const items = [
    { kind: "user", id: "u1", text: "Check auth", imageCount: 0 },
    mkTool("tc1", "t1", "read_file", "Read file"),
    mkTool("tc2", "t1", "grep_search", "Search"),
    { kind: "assistant", id: "a1", turnId: "t1", reasoning: "step 1", text: "Found it." },
    { kind: "info", id: "i1", text: "Note" },
    { kind: "user", id: "u2", text: "And tests?", imageCount: 0 },
    mkTool("tc3", "t2", "read_file", "Read file"),
    { kind: "assistant", id: "a2", turnId: "t2", reasoning: "", text: "Tests pass." },
  ];

  const groups = groupSideQuestionTurns(items);
  assert.equal(groups.length, 2);
  assert.equal(groups[0]?.user?.text, "Check auth");
  assert.equal(groups[0]?.tools.length, 2);
  assert.equal(groups[0]?.reasoning, "step 1");
  assert.equal(groups[0]?.assistant?.text, "Found it.");
  assert.equal(groups[0]?.notes.length, 1);

  assert.equal(groups[1]?.user?.text, "And tests?");
  assert.equal(groups[1]?.tools.length, 1);
  assert.equal(groups[1]?.assistant?.text, "Tests pass.");
});

test("btw slash chip classifies as chip, maps to btw icon, and survives draft round-trip", () => {
  const btwOp = {
    op: "btw",
    description: "Ask a side question without interrupting the main turn",
    args: "[<question>]",
  };
  assert.equal(classifySlashBehavior(btwOp), "chip");
  assert.equal(iconKindForCommand("btw"), "btw");

  const ranked = rankSlashPopupItems("/btw", [btwOp], [], false, [], 10);
  assert.equal(ranked.length, 1);
  assert.equal(ranked[0]?.icon, "btw");
  assert.equal(ranked[0]?.behavior, "chip");

  const chip = popupItemToChip(ranked[0]);
  const encoded = encodeComposerDraftText("what does this flag do?", [chip]);
  const decoded = decodeComposerDraftText(encoded);
  assert.equal(decoded.text, "what does this flag do?");
  assert.equal(decoded.chips.length, 1);
  assert.equal(decoded.chips[0]?.op, "btw");
  assert.equal(decoded.chips[0]?.icon, "btw");
});

test("PanelTabStore setTabTitle, replaceBtwTabs, breadcrumbs, and layout support btw tabs", () => {
  assert.equal(btwTabId("sess-1"), "btw:sess-1");
  assert.equal(btwTabId("btw:sess-1"), "btw:sess-1");
  assert.equal(parseBtwTabId("btw:sess-1"), "sess-1");
  assert.equal(parseBtwTabId("file:a.ts"), null);
  assert.equal(shouldShowContentColumn("btw", 260, false), true);

  const store = new PanelTabStore({ includeFilesHome: true });
  store.openTab({
    id: fileTabId("src/app.ts"),
    kind: "file",
    title: "app.ts",
    path: "src/app.ts",
    closable: true,
  });
  store.openTab({
    id: planTabId("docs/plans/p.md"),
    kind: "plan",
    title: "p.md",
    path: "docs/plans/p.md",
    closable: true,
  });
  store.openTab({
    id: btwTabId("s1"),
    kind: "btw",
    title: "Initial title",
    closable: true,
  });

  assert.equal(store.setTabTitle(btwTabId("s1"), "Renamed title"), true);
  assert.equal(store.setTabTitle(btwTabId("s1"), "Renamed title"), false);
  assert.equal(store.findTab(btwTabId("s1"))?.title, "Renamed title");

  const crumbs = buildBreadcrumbs(store.findTab(btwTabId("s1")), "myrepo");
  assert.deepEqual(crumbs, [
    { label: "Side Question", isCurrent: false },
    { label: "Renamed title", isCurrent: true },
  ]);

  const removed = store.replaceBtwTabs(
    [
      {
        id: btwTabId("s2"),
        kind: "btw",
        title: "Second session btw",
        closable: true,
      },
    ],
    btwTabId("s2"),
  );
  assert.deepEqual(removed, [btwTabId("s1")]);
  assert.equal(store.getActiveId(), btwTabId("s2"));
  assert.ok(store.findTab(FILES_TAB_ID), "Files home tab must stay intact");
  assert.ok(store.findTab(fileTabId("src/app.ts")), "File tab must stay intact");
  assert.ok(store.findTab(planTabId("docs/plans/p.md")), "Plan tab must stay intact");
  assert.equal(store.findTab(btwTabId("s1")), undefined);
});

async function loadBundledHelpers() {
  const out = await esbuild.build({
    stdin: {
      contents: `
        export { buildSessionListFilteredParams } from "./rpc.ts";
        export { recordDeferredParentBtwTab } from "./workspace.ts";
      `,
      resolveDir: fileURLToPath(new URL("../src", import.meta.url)),
      loader: "ts",
    },
    bundle: true,
    write: false,
    format: "esm",
    treeShaking: true,
    target: ["es2022"],
    logLevel: "silent",
  });
  const code = out.outputFiles[0].text;
  return import(`data:text/javascript;base64,${Buffer.from(code).toString("base64")}`);
}

const { buildSessionListFilteredParams, recordDeferredParentBtwTab } = await loadBundledHelpers();

test("buildSessionListFilteredParams forwards hostId and parentSessionId without undefined keys", () => {
  const both = buildSessionListFilteredParams("/srv/repo", "", "parent-1", "ssh-prod");
  assert.deepEqual(both, {
    root: "/srv/repo",
    scope: "",
    parentSessionId: "parent-1",
    hostId: "ssh-prod",
  });

  const localOnly = buildSessionListFilteredParams("/local/repo", "", "parent-1", "");
  assert.deepEqual(localOnly, {
    root: "/local/repo",
    scope: "",
    parentSessionId: "parent-1",
  });
  assert.equal("hostId" in localOnly, false);

  const hostOnly = buildSessionListFilteredParams("/srv/repo", "all", "", "ssh-prod");
  assert.deepEqual(hostOnly, {
    root: "/srv/repo",
    scope: "all",
    hostId: "ssh-prod",
  });
  assert.equal("parentSessionId" in hostOnly, false);

  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  assert.match(
    wsSrc,
    /rpc\.sessionList\(root,\s*"",\s*parentSessionId,\s*hostId\)/,
    "hydrateSessionSideQuestions must forward hostId for remote SSH workspaces",
  );
});

test("handleSideQuestionRootKeydown contains Escape inside docked SideQuestionTab unless a dialog is open", () => {
  const mkEvent = (key) => {
    let prevented = false;
    let stopped = false;
    return {
      key,
      preventDefault() {
        prevented = true;
      },
      stopPropagation() {
        stopped = true;
      },
      get prevented() {
        return prevented;
      },
      get stopped() {
        return stopped;
      },
    };
  };

  const escNoDialog = mkEvent("Escape");
  assert.equal(handleSideQuestionRootKeydown(escNoDialog, false), true);
  assert.equal(escNoDialog.prevented, true);
  assert.equal(escNoDialog.stopped, true);

  const escWithDialog = mkEvent("Escape");
  assert.equal(handleSideQuestionRootKeydown(escWithDialog, true), false);
  assert.equal(escWithDialog.prevented, false);
  assert.equal(escWithDialog.stopped, false);

  const enterEv = mkEvent("Enter");
  assert.equal(handleSideQuestionRootKeydown(enterEv, false), false);
  assert.equal(enterEv.prevented, false);
  assert.equal(enterEv.stopped, false);

  const tabSrc = readFileSync(new URL("../src/side_question_tab.ts", import.meta.url), "utf8");
  assert.match(
    tabSrc,
    /rootEl\.addEventListener\("keydown",\s*\(ev:\s*KeyboardEvent\)\s*=>\s*\{\s*handleSideQuestionRootKeydown\(ev,\s*Boolean\(document\.querySelector\("dialog\[open\]"\)\)\);/,
    "SideQuestionTab rootEl must contain Escape keydown events",
  );
});

test("recordDeferredParentBtwTab preserves background-forked tabs for inactive parent sessions", () => {
  const stateMap = new Map();

  recordDeferredParentBtwTab(stateMap, "parent-a", "sq-1");
  assert.deepEqual(stateMap.get("parent-a"), {
    openKeys: ["sq-1"],
    activeKey: "sq-1",
  });

  recordDeferredParentBtwTab(stateMap, "parent-a", "sq-2");
  assert.deepEqual(stateMap.get("parent-a"), {
    openKeys: ["sq-1", "sq-2"],
    activeKey: "sq-2",
  });

  // Duplicate key moves activeKey without duplicating openKeys.
  recordDeferredParentBtwTab(stateMap, "parent-a", "sq-1");
  assert.deepEqual(stateMap.get("parent-a"), {
    openKeys: ["sq-1", "sq-2"],
    activeKey: "sq-1",
  });

  // Ignores empty parentSessionId or key.
  recordDeferredParentBtwTab(stateMap, "", "sq-3");
  recordDeferredParentBtwTab(stateMap, "parent-b", "");
  assert.equal(stateMap.has(""), false);
  assert.equal(stateMap.has("parent-b"), false);

  const wsSrc = readFileSync(new URL("../src/workspace.ts", import.meta.url), "utf8");
  assert.match(
    wsSrc,
    /if\s*\(this\.activeSessionId === parentSessionId\)\s*\{\s*this\.openSideQuestionTabInPanel\(rec,\s*false\);\s*\}\s*else\s*\{\s*recordDeferredParentBtwTab\(this\.parentBtwTabState,\s*parentSessionId,\s*rec\.key\);/,
    "handleBtwSubmission must guard openSideQuestionTabInPanel against session switches during sessionFork",
  );
  assert.match(
    wsSrc,
    /if\s*\(rec\.sessionView === null && rec\.sessionId !== ""\)\s*\{\s*await this\.hydrateLiveSideQuestion\(rec,\s*\{\s*silent:\s*true\s*\}\);/,
    "copyLatestSideQuestionAnswer must lazily hydrate saved unhydrated Side Questions",
  );
  const tabSrc = readFileSync(new URL("../src/side_question_tab.ts", import.meta.url), "utf8");
  assert.match(
    tabSrc,
    /setTextIfChanged\(this\.stopBtnEl,\s*nextText\)/,
    "SideQuestionTab syncStopButton must avoid detaching button Text nodes on spinner ticks",
  );
});
