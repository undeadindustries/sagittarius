// DOM-free unit tests for FileDocument (src/file_document.ts):
// split-view sync via syncAnnotation, undo/redo routing to primary, primary
// promotion on close, last-view dirty close prompt, and conflict/banner/
// diagnostics broadcasting across views.
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { diagnosticCount, forEachDiagnostic, setDiagnostics } from "@codemirror/lint";
import { EditorState, Transaction } from "@codemirror/state";

import {
  FileDocument,
  PROMOTED_UNDO_RESET_NOTICE,
  historyExtensionForRole,
  syncAnnotation,
} from "../src/file_document.ts";

/**
 * Headless CodeMirror view backed solely by EditorState (no browser DOM).
 * Implements FileDocumentView so FileDocument can drive it identically to
 * FileEditorTab.
 */
class HeadlessEditorView {
  constructor(doc, { mount = true } = {}) {
    this.doc = doc;
    this.state = null;
    this.dispatches = 0;
    this.banners = [];
    this.notices = [];
    this.hunks = [];
    this.flashes = [];
    this.promotions = 0;
    this.relPath = doc.relPath;
    this.target = {
      get state() {
        return self.state;
      },
      dispatch: (...specs) => {
        if (!this.state) return;
        this.dispatches++;
        const tr =
          specs.length === 1 && specs[0] instanceof Transaction
            ? specs[0]
            : this.state.update(...specs);
        this.state = tr.state;
        this.doc.handleViewTransactions(this, [tr]);
      },
    };
    const self = this;
    doc.attachView(this);
    const content = doc.getContent();
    if (mount && content && content.kind === "text") {
      this.mountState(doc.getLiveText() ?? content.text);
    }
  }

  mountState(text, selection = null) {
    const isPrimary = this.doc.ensureMountedPrimary(this);
    this.state = EditorState.create({
      doc: text,
      ...(selection ? { selection } : {}),
      extensions: [historyExtensionForRole(isPrimary)],
    });
    if (!isPrimary) {
      const mirrored = this.doc.getMirroredDiagnostics();
      if (mirrored.length > 0) {
        const spec = setDiagnostics(this.state, mirrored);
        this.state = this.state.update({
          ...spec,
          annotations: syncAnnotation.of(true),
        }).state;
      }
    }
  }

  get text() {
    return this.state ? this.state.doc.toString() : "";
  }

  getEditorTarget() {
    return this.state ? this.target : null;
  }

  onContentChange(content) {
    if (content.kind !== "text") {
      this.state = null;
      return;
    }
    if (this.state && content.preserveViewport) {
      const prevSel = this.state.selection.main;
      const anchor = Math.min(prevSel.anchor, content.text.length);
      const head = Math.min(prevSel.head, content.text.length);
      this.target.dispatch({
        changes: { from: 0, to: this.state.doc.length, insert: content.text },
        selection: { anchor, head },
        annotations: syncAnnotation.of(true),
      });
      return;
    }
    this.mountState(content.text);
  }

  onBannerChange(banner) {
    this.banners.push(banner);
  }

  onTransientFlash(message) {
    this.flashes.push(message);
  }

  onStatusNoticeChange(notice) {
    this.notices.push(notice);
  }

  onPendingHunksChange(hunks) {
    this.hunks.push(hunks);
  }

  onRelPathChange(nextRel) {
    this.relPath = nextRel;
  }

  onPromoteToPrimary(currentText) {
    this.promotions++;
    const prevSel = this.state ? this.state.selection.main : null;
    const anchor = prevSel ? Math.min(prevSel.anchor, currentText.length) : 0;
    const head = prevSel ? Math.min(prevSel.head, currentText.length) : 0;
    this.mountState(currentText, prevSel ? { anchor, head } : null);
  }

  close() {
    this.doc.detachView(this);
  }
}

function makeMemoryDoc(initialText = "hello world", overrides = {}) {
  let diskText = initialText;
  let diskHash = "hash-1";
  let diskMtime = 1000;
  let saveCalls = 0;
  const docChanges = [];
  const dirtyChanges = [];

  const doc = new FileDocument({
    relPath: "src/app.ts",
    editable: true,
    statFile: async () => ({
      size: Buffer.byteLength(diskText, "utf8"),
      mtimeNano: diskMtime,
      hash: diskHash,
    }),
    readFile: async () => ({
      text: diskText,
      size: Buffer.byteLength(diskText, "utf8"),
      mtimeNano: diskMtime,
      hash: diskHash,
      eol: "lf",
      bom: false,
      binary: false,
      truncated: false,
    }),
    saveFile: async (params) => {
      saveCalls++;
      if (params.ifHash && params.ifHash !== diskHash) {
        throw new Error("-32016: conflict");
      }
      diskText = params.text;
      diskHash = `hash-${saveCalls + 1}`;
      diskMtime += 100;
      return { hash: diskHash, mtimeNano: diskMtime };
    },
    onDirtyChange: (dirty) => dirtyChanges.push(dirty),
    onDocChanged: (snap) => docChanges.push(snap),
    ...overrides,
  });

  return {
    doc,
    docChanges,
    dirtyChanges,
    getSaveCalls: () => saveCalls,
    setDisk: (nextText, nextHash, nextMtime) => {
      diskText = nextText;
      diskHash = nextHash;
      diskMtime = nextMtime;
    },
  };
}

describe("FileDocument split-view sync", () => {
  it("keeps primary and secondary views in sync without infinite ping-pong", async () => {
    const { doc, docChanges, dirtyChanges } = makeMemoryDoc("hello");
    const primary = new HeadlessEditorView(doc);
    await doc.loadFromDisk(false);
    const secondary = new HeadlessEditorView(doc);

    assert.equal(doc.isPrimaryView(primary), true);
    assert.equal(doc.isPrimaryView(secondary), false);
    assert.equal(primary.text, "hello");
    assert.equal(secondary.text, "hello");

    // Edit in primary -> syncs to secondary, fires onDocChanged once.
    primary.dispatches = 0;
    secondary.dispatches = 0;
    primary.target.dispatch({ changes: { from: 5, insert: " world" } });

    assert.equal(primary.text, "hello world");
    assert.equal(secondary.text, "hello world");
    assert.equal(primary.dispatches, 1);
    assert.equal(secondary.dispatches, 1);
    assert.equal(docChanges.length, 1);
    assert.equal(docChanges[0].text, "hello world");
    assert.deepEqual(dirtyChanges, [true]);

    // Edit in secondary -> syncs to primary, fires onDocChanged once.
    primary.dispatches = 0;
    secondary.dispatches = 0;
    secondary.target.dispatch({ changes: { from: 11, insert: "!" } });

    assert.equal(primary.text, "hello world!");
    assert.equal(secondary.text, "hello world!");
    assert.equal(primary.dispatches, 1);
    assert.equal(secondary.dispatches, 1);
    assert.equal(docChanges.length, 2);
    assert.equal(docChanges[1].text, "hello world!");

    doc.dispose();
  });

  it("routes undo/redo from secondary to primary and updates both views", async () => {
    const { doc } = makeMemoryDoc("base");
    const primary = new HeadlessEditorView(doc);
    await doc.loadFromDisk(false);
    const secondary = new HeadlessEditorView(doc);

    // Type in secondary; forwarded change lands in primary's history().
    secondary.target.dispatch({ changes: { from: 4, insert: " edit" } });
    assert.equal(primary.text, "base edit");
    assert.equal(secondary.text, "base edit");
    assert.equal(doc.isDirtyBuffer(), true);

    // Undo via FileDocument (same path secondary's Mod-z keymap invokes).
    assert.equal(doc.runUndo(), true);
    assert.equal(primary.text, "base");
    assert.equal(secondary.text, "base");
    assert.equal(doc.isDirtyBuffer(), false);

    // Redo restores both views.
    assert.equal(doc.runRedo(), true);
    assert.equal(primary.text, "base edit");
    assert.equal(secondary.text, "base edit");
    assert.equal(doc.isDirtyBuffer(), true);

    doc.dispose();
  });
});

describe("FileDocument primary promotion", () => {
  it("promotes secondary when primary closes, preserves text/selection, shows status note, and rebuilds with history", async () => {
    const scheduled = [];
    const { doc } = makeMemoryDoc("alpha");
    const docWithTimer = new FileDocument({
      relPath: "src/app.ts",
      editable: true,
      statFile: async () => ({ size: 5, mtimeNano: 1000, hash: "h1" }),
      readFile: async () => ({
        text: "alpha",
        size: 5,
        mtimeNano: 1000,
        hash: "h1",
        eol: "lf",
        bom: false,
        binary: false,
        truncated: false,
      }),
      setTimer: (fn, ms) => {
        const id = scheduled.length + 1;
        scheduled.push({ id, fn, ms, cleared: false });
        return id;
      },
      clearTimer: (id) => {
        const entry = scheduled.find((t) => t.id === id);
        if (entry) entry.cleared = true;
      },
    });
    doc.dispose();

    const primary = new HeadlessEditorView(docWithTimer);
    await docWithTimer.loadFromDisk(false);
    const secondary = new HeadlessEditorView(docWithTimer);

    primary.target.dispatch({ changes: { from: 5, insert: " beta" } });
    // Place selection on secondary before closing primary.
    secondary.target.dispatch({ selection: { anchor: 2, head: 7 } });
    assert.equal(secondary.text, "alpha beta");

    // Close primary -> secondary is promoted.
    primary.close();

    assert.equal(docWithTimer.viewCount(), 1);
    assert.equal(docWithTimer.isPrimaryView(secondary), true);
    assert.equal(secondary.promotions, 1);
    assert.equal(secondary.text, "alpha beta");
    assert.equal(secondary.state.selection.main.anchor, 2);
    assert.equal(secondary.state.selection.main.head, 7);

    // Status notice was broadcast to the promoted view.
    assert.deepEqual(docWithTimer.getStatusNotice(), {
      text: PROMOTED_UNDO_RESET_NOTICE,
      isError: false,
    });
    assert.equal(secondary.notices.at(-1)?.text, PROMOTED_UNDO_RESET_NOTICE);

    // Promoted view now owns fresh history(): new edits can be undone/redone.
    secondary.target.dispatch({ changes: { from: 10, insert: " gamma" } });
    assert.equal(secondary.text, "alpha beta gamma");
    assert.equal(docWithTimer.runUndo(), true);
    assert.equal(secondary.text, "alpha beta");
    assert.equal(docWithTimer.runRedo(), true);
    assert.equal(secondary.text, "alpha beta gamma");

    // Auto-clear timer clears the temporary notice when it fires.
    assert.equal(scheduled.length, 1);
    scheduled[0].fn();
    assert.equal(docWithTimer.getStatusNotice(), null);

    docWithTimer.dispose();
  });

  it("does NOT call onPromoteToPrimary or show undo-reset notice for non-text documents", async () => {
    const doc = new FileDocument({
      relPath: "assets/data.bin",
      editable: true,
      statFile: async () => ({ size: 128, mtimeNano: 1000, hash: "bin-1" }),
      readFile: async () => ({
        text: "",
        size: 128,
        mtimeNano: 1000,
        hash: "bin-1",
        eol: "lf",
        bom: false,
        binary: true,
        truncated: false,
      }),
    });

    const primary = new HeadlessEditorView(doc);
    await doc.loadFromDisk(false);
    const secondary = new HeadlessEditorView(doc);

    assert.equal(doc.getContent()?.kind, "binary");
    assert.equal(doc.isPrimaryView(primary), true);
    assert.equal(doc.isPrimaryView(secondary), false);

    // Closing primary must promote index without calling onPromoteToPrimary or showing undo notice.
    primary.close();

    assert.equal(doc.viewCount(), 1);
    assert.equal(doc.isPrimaryView(secondary), true);
    assert.equal(secondary.promotions, 0);
    assert.equal(secondary.state, null);
    assert.equal(doc.getStatusNotice(), null);
    assert.equal(secondary.notices.length, 0);

    doc.dispose();
  });

  it("promotes mounted views[1] over unmounted background views[0] without undo-reset notice so undo/redo work", async () => {
    const { doc } = makeMemoryDoc("hello");

    // Simulate an unmounted background tab in group 0 attached first.
    const bgView = new HeadlessEditorView(doc, { mount: false });
    await doc.loadFromDisk(false);
    // Keep bgView unmounted (simulating a hidden/background tab whose CodeMirror never mounted).
    bgView.state = null;
    assert.equal(bgView.getEditorTarget(), null);
    assert.equal(doc.isPrimaryView(bgView), true);

    // Group 1 opens and mounts the same file -> ensureMountedPrimary swaps it to views[0].
    const activeView = new HeadlessEditorView(doc);
    assert.equal(doc.isPrimaryView(activeView), true);
    assert.equal(doc.isPrimaryView(bgView), false);
    assert.equal(doc.getStatusNotice(), null);
    assert.equal(activeView.notices.length, 0);

    // Editing and undo/redo work immediately on activeView.
    activeView.target.dispatch({ changes: { from: 5, insert: " world" } });
    assert.equal(activeView.text, "hello world");
    assert.equal(doc.runUndo(), true);
    assert.equal(activeView.text, "hello");
    assert.equal(doc.runRedo(), true);
    assert.equal(activeView.text, "hello world");

    // If the background tab is later mounted, it mounts cleanly as a secondary view.
    bgView.mountState(doc.getLiveText() ?? "");
    assert.equal(doc.isPrimaryView(activeView), true);
    assert.equal(doc.isPrimaryView(bgView), false);
    assert.equal(bgView.text, "hello world");

    // Undo still works and syncs to both views.
    assert.equal(doc.runUndo(), true);
    assert.equal(activeView.text, "hello");
    assert.equal(bgView.text, "hello");

    doc.dispose();
  });
});

describe("FileDocument close prompt policy", () => {
  it("prompts on dirty close ONLY when the last view is closing", async () => {
    const prompts = [];
    let nextChoice = "cancel";
    const { doc, getSaveCalls } = makeMemoryDoc("clean", {
      onConfirmCloseDirty: async (relPath) => {
        prompts.push(relPath);
        return nextChoice;
      },
    });

    const primary = new HeadlessEditorView(doc);
    await doc.loadFromDisk(false);
    const secondary = new HeadlessEditorView(doc);

    // Make document dirty.
    primary.target.dispatch({ changes: { from: 5, insert: "!" } });
    assert.equal(doc.isDirtyBuffer(), true);
    assert.equal(doc.viewCount(), 2);

    // Closing 1st of 2 views must NOT prompt.
    assert.equal(doc.shouldPromptOnClose(), false);
    assert.equal(await doc.canCloseView(secondary), true);
    assert.equal(prompts.length, 0);
    secondary.close();

    // Now only 1 view remains -> closing it MUST prompt.
    assert.equal(doc.viewCount(), 1);
    assert.equal(doc.shouldPromptOnClose(), true);

    nextChoice = "cancel";
    assert.equal(await doc.canCloseView(primary), false);
    assert.deepEqual(prompts, ["src/app.ts"]);

    nextChoice = "save";
    assert.equal(await doc.canCloseView(primary), true);
    assert.equal(getSaveCalls(), 1);
    assert.equal(doc.isDirtyBuffer(), false);

    doc.dispose();
  });
});

describe("FileDocument broadcasts (banners, hunks, diagnostics)", () => {
  it("broadcasts conflict banner, diff hunks, and external reload to all views", async () => {
    const { doc, setDisk } = makeMemoryDoc("line1\nline2");
    const v1 = new HeadlessEditorView(doc);
    await doc.loadFromDisk(false);
    const v2 = new HeadlessEditorView(doc);

    // Diff gutter hunks broadcast to all views.
    const hunks = [{ id: "h1", oldStart: 1, oldLines: 1, newStart: 1, newLines: 1, lines: [] }];
    doc.setPendingHunks(hunks);
    assert.equal(v1.hunks.at(-1), hunks);
    assert.equal(v2.hunks.at(-1), hunks);

    // Clean external change reloads both views and flashes both.
    setDisk("line1\nline2-ext", "hash-ext-1", 2000);
    await doc.notifyExternalChange(2000);
    assert.equal(v1.text, "line1\nline2-ext");
    assert.equal(v2.text, "line1\nline2-ext");
    assert.equal(v1.flashes.at(-1), "Updated on disk");
    assert.equal(v2.flashes.at(-1), "Updated on disk");

    // Dirty external change broadcasts conflict banner to both views.
    v1.target.dispatch({ changes: { from: 0, insert: "dirty-" } });
    setDisk("line1\nline2-ext-2", "hash-ext-2", 3000);
    await doc.notifyExternalChange(3000);
    assert.equal(doc.hasDiskConflict(), true);
    assert.equal(v1.banners.at(-1)?.kind, "conflict");
    assert.equal(v2.banners.at(-1)?.kind, "conflict");

    doc.dispose();
  });

  it("mirrors LSP diagnostics from primary to secondary views via @codemirror/lint", async () => {
    const { doc } = makeMemoryDoc("const x = 1;");
    const primary = new HeadlessEditorView(doc);
    await doc.loadFromDisk(false);
    const secondary = new HeadlessEditorView(doc);

    const diag = { from: 6, to: 7, severity: "error", message: "unused variable x" };
    primary.target.dispatch(setDiagnostics(primary.state, [diag]));

    assert.equal(diagnosticCount(primary.state), 1);
    assert.equal(diagnosticCount(secondary.state), 1);

    const mirrored = [];
    forEachDiagnostic(secondary.state, (d, from, to) => {
      mirrored.push({ message: d.message, severity: d.severity, from, to });
    });
    assert.deepEqual(mirrored, [
      { message: "unused variable x", severity: "error", from: 6, to: 7 },
    ]);

    // A newly attached 3rd view immediately receives the current mirrored diagnostics.
    const tertiary = new HeadlessEditorView(doc);
    assert.equal(diagnosticCount(tertiary.state), 1);

    // Clearing diagnostics on primary clears them on all secondaries.
    primary.target.dispatch(setDiagnostics(primary.state, []));
    assert.equal(diagnosticCount(primary.state), 0);
    assert.equal(diagnosticCount(secondary.state), 0);
    assert.equal(diagnosticCount(tertiary.state), 0);

    doc.dispose();
  });

  it("untitled FileDocument starts pre-loaded, skips disk I/O & LSP, hydrates without stat, and promotes on Save As", async () => {
    let readCalls = 0;
    let statCalls = 0;
    let saveAsCalls = 0;
    const docChanges = [];

    const doc = new FileDocument({
      relPath: "untitled:buf-1",
      editable: true,
      untitled: true,
      untitledTitle: "Untitled-1",
      readFile: async () => {
        readCalls++;
        return null;
      },
      statFile: async () => {
        statCalls++;
        return null;
      },
      onDocChanged: (snap) => docChanges.push(snap),
      onSaveUntitledAs: async (targetDoc) => {
        saveAsCalls++;
        targetDoc.promoteFromUntitled("notes/saved.md", "hash-new", 9999);
        return true;
      },
    });

    assert.equal(doc.isUntitled(), true);
    assert.equal(doc.getUntitledTitle(), "Untitled-1");
    assert.equal(doc.isLoaded(), true);
    assert.equal(doc.isLspEligible(), false);
    assert.equal(doc.getContent()?.kind, "text");

    const view = new HeadlessEditorView(doc);
    assert.equal(view.text, "");

    // loadFromDisk and notifyExternalChange are no-ops while untitled.
    await doc.loadFromDisk(false);
    await doc.notifyExternalChange(12345);
    assert.equal(readCalls, 0);
    assert.equal(statCalls, 0);

    // hydrateFromHotExit restores text and skips verifyRestoredAgainstDisk (no statFile call).
    doc.hydrateFromHotExit({
      v: 1,
      wsKey: "local:/repo",
      root: "/repo",
      relPath: "untitled:buf-1",
      untitled: true,
      title: "Untitled-1",
      text: "restored draft",
      eol: "lf",
      bom: false,
      baseHash: "",
      baseMtimeNano: 0,
      savedAt: "2026-12-10T00:00:00Z",
    });
    assert.equal(view.text, "restored draft");
    assert.equal(doc.isDirtyBuffer(), true);
    assert.equal(doc.isRestoredUnconfirmed(), true);
    assert.equal(doc.isLspEligible(), false);
    assert.equal(statCalls, 0);

    // Editing updates snapshot with untitled metadata.
    view.target.dispatch({ changes: { from: view.text.length, insert: "!" } });
    assert.equal(docChanges.at(-1)?.untitled, true);
    assert.equal(docChanges.at(-1)?.title, "Untitled-1");

    // save() invokes onSaveUntitledAs and promotes to a disk-backed file.
    const ok = await doc.save(false);
    assert.equal(ok, true);
    assert.equal(saveAsCalls, 1);
    assert.equal(doc.isUntitled(), false);
    assert.equal(doc.relPath, "notes/saved.md");
    assert.equal(view.relPath, "notes/saved.md");
    assert.equal(doc.isDirtyBuffer(), false);
    assert.equal(doc.isLspEligible(), true);
    assert.equal(doc.getBaseHash(), "hash-new");
    assert.equal(doc.getLastKnownMtime(), 9999);

    doc.dispose();
  });

  it("SVG preview toggle preserves unsaved edits without reloading from disk", async () => {
    let readCalls = 0;
    const diskSvg = "<svg><circle r=\"1\"/></svg>";
    const doc = new FileDocument({
      relPath: "assets/logo.svg",
      editable: true,
      statFile: async () => ({
        path: "assets/logo.svg",
        size: diskSvg.length,
        mtimeNano: 100,
      }),
      readFile: async () => {
        readCalls++;
        return {
          text: diskSvg,
          encoding: "utf-8",
          binary: false,
          truncated: false,
          size: diskSvg.length,
          hash: "h-svg-1",
          mtimeNano: 100,
          eol: "lf",
          bom: false,
        };
      },
    });

    await doc.loadFromDisk(false);
    assert.equal(readCalls, 1);
    assert.equal(doc.getContent()?.kind, "image");

    // Switch to SVG source while clean -> loads from disk.
    doc.setPreferSvgSource(true);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(readCalls, 2);
    assert.equal(doc.getContent()?.kind, "text");

    const view = new HeadlessEditorView(doc);
    assert.equal(view.text, diskSvg);

    // Edit SVG source so buffer becomes dirty.
    const editedSvg = "<svg><circle r=\"9\"/></svg>";
    view.target.dispatch({
      changes: { from: 0, to: view.text.length, insert: editedSvg },
    });
    assert.equal(doc.isDirtyBuffer(), true);

    // Toggle to preview while dirty -> renders preview from currentText without disk reload.
    doc.setPreferSvgSource(false);
    assert.equal(readCalls, 2, "must not reload from disk when dirty");
    assert.equal(doc.isDirtyBuffer(), true, "dirty flag must remain true");
    const previewContent = doc.getContent();
    assert.equal(previewContent?.kind, "image");
    assert.equal(
      previewContent?.dataUrl,
      `data:image/svg+xml;utf8,${encodeURIComponent(editedSvg)}`,
    );
    assert.deepEqual(view.banners.at(-1), { kind: "svg-toggle", showingSource: false });

    // Toggle back to source while dirty -> remounts unsaved text without disk reload.
    doc.setPreferSvgSource(true);
    assert.equal(readCalls, 2, "must not reload from disk when switching back to source");
    assert.equal(doc.isDirtyBuffer(), true, "dirty flag must still remain true");
    assert.equal(doc.getContent()?.kind, "text");
    assert.equal(view.text, editedSvg);
    assert.deepEqual(view.banners.at(-1), { kind: "svg-toggle", showingSource: true });

    doc.dispose();
  });

  it("loadRemainingReadOnlyChunks resets banner loadingAll=false on failure", async () => {
    const toasts = [];
    const doc = new FileDocument({
      relPath: "big.log",
      editable: true,
      readFile: async () => {
        throw new Error("network timeout");
      },
      onToast: (msg, isErr) => toasts.push({ msg, isErr }),
    });
    const view = new HeadlessEditorView(doc, { mount: false });

    await doc.loadRemainingReadOnlyChunks(4096, 20000);

    assert.deepEqual(view.banners.at(-1), {
      kind: "large-readonly",
      totalBytes: 20000,
      loadedBytes: 4096,
      loadingAll: false,
    });
    assert.equal(toasts.length, 1);
    assert.equal(toasts[0]?.isErr, true);
    doc.dispose();
  });
});
