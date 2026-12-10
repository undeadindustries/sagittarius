/**
 * Base-bundle entry point for editor language-server features.
 *
 * Holds the two window-level inputs (daemon capability, right panel
 * visibility) and loads the heavy manager chunk on first use. Only type
 * imports cross into session.ts/manager.ts, so esbuild keeps
 * @codemirror/lsp-client, marked, and the protocol types out of app.js.
 */

import type { EditorState, StateEffect } from "@codemirror/state";
import type { FSRef } from "../types.ts";
import type { LspSessionManager } from "./session.ts";

export type { LspDocBinding, LspOpenFileSnapshot, LspStatus, LspStatusKind } from "./session.ts";

/** What an editor tab needs from its workspace to join a language session. */
export interface EditorLspHost {
  readonly ref: FSRef;
  /**
   * Opens a workspace-relative file as an editor tab (cross-file go to
   * definition, references, rename) and resolves to its CodeMirror view once
   * loaded, or null.
   */
  openFile(relPath: string): Promise<unknown>;
  /** Returns live state for an already-open workspace file, or null if not open. */
  getOpenFile?(relPath: string): import("./session.ts").LspOpenFileSnapshot | null;
  /** Shows a brief user-facing notice or error toast. */
  showNotice?(message: string, isError?: boolean): void;
}

/** Subset of the session manager the editor uses. */
export type EditorLspManager = Pick<LspSessionManager, "open" | "close" | "touch" | "sync">;

let supported = false;
let panelOpen = false;
let manager: LspSessionManager | null = null;
let loading: Promise<LspSessionManager | null> | null = null;
let clearDiagnostics: ((state: EditorState) => readonly StateEffect<unknown>[]) | null = null;

/** Window-wide facade; see module comment. */
export const editorLsp = {
  /** Mirrors the daemon's editorLsp capability (re-applied after reconnects). */
  setSupported(ok: boolean): void {
    supported = ok;
    manager?.setSupported(ok);
  },

  /** Mirrors right panel visibility; collapsing stops servers after a grace period. */
  setPanelOpen(open: boolean): void {
    panelOpen = open;
    manager?.setPanelOpen(open);
  },

  /** Whether language features can run at all; cheap check before loading. */
  isSupported(): boolean {
    return supported;
  },

  /**
   * Effects that clear language-server diagnostics from an editor state; add
   * them to the transaction that removes the client extension. Empty until
   * the chunk has loaded, which is fine: no chunk means no diagnostics.
   */
  clearDiagnosticsEffects(state: EditorState): readonly StateEffect<unknown>[] {
    return clearDiagnostics ? clearDiagnostics(state) : [];
  },

  /**
   * Loads the manager chunk. Resolves null when the daemon lacks the
   * capability or the chunk fails to load; a failed load is retried on the
   * next call instead of being cached.
   */
  load(): Promise<EditorLspManager | null> {
    if (!supported) return Promise.resolve(null);
    if (manager) return Promise.resolve(manager);
    loading ??= import("./manager.ts").then(
      (mod) => {
        clearDiagnostics = mod.clearDiagnosticsEffects;
        manager = mod.createEditorLspManager({ supported, panelOpen });
        return manager;
      },
      (err: unknown) => {
        console.error("[lsp] failed to load language server support", err);
        loading = null;
        return null;
      },
    );
    return loading;
  },
};
