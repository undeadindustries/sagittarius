/**
 * Lazy chunk for editor language-server features (Right Panel L2 + F1).
 *
 * Everything that pulls in @codemirror/lsp-client (and through it marked and
 * the LSP protocol types) lives behind this module, which facade.ts loads
 * with a dynamic import the first time a supported file tab opens. The base
 * bundle never contains this code.
 */

import type { Extension, Text } from "@codemirror/state";
import { EditorView, ViewPlugin, keymap } from "@codemirror/view";
import {
  LSPClient,
  LSPPlugin,
  Workspace,
  hoverTooltips,
  jumpToDefinitionKeymap,
  serverCompletion,
  serverDiagnostics,
  signatureHelp,
  type LSPClientExtension,
  type WorkspaceFile,
} from "@codemirror/lsp-client";
import { rpc } from "../rpc.ts";
import { clientIsMac } from "../shortcuts.ts";
import {
  clampLspPositionToOffset,
  lspFormatKeymap,
  type LspPosition,
  type LspRange,
} from "./format.ts";
import {
  lspFindReferencesKeymap,
  lspReferencesPanelExtension,
  type LspReferencesHost,
} from "./references.ts";
import { lspRenameKeymap, type LspRenameHost } from "./rename.ts";
import { sanitizeLspHtml } from "./sanitize.ts";
import {
  type LspClientHandle,
  type LspClientInit,
  LspSessionManager,
} from "./session.ts";
import type { RelayTransport } from "./transport.ts";
import { sameFileUri } from "./uri.ts";

/** Re-exported for the facade, which reaches this chunk only via dynamic import. */
export { clearDiagnosticsEffects } from "./diagnostics.ts";

/**
 * Request timeout for the client. lsp-client defaults to 3 s, which is too
 * short for initialize on a cold gopls/rust-analyzer in a large module.
 */
const LSP_REQUEST_TIMEOUT_MS = 10_000;

/** CSS class toggled on view.dom while the primary modifier is held over an LSP editor. */
const MOD_HOVER_CLASS = "sag-lsp-mod-hover";

/** lsp-client declares this interface but does not export it. */
type WorkspaceFileUpdate = ReturnType<Workspace["syncFiles"]>[number];

class TabWorkspaceFile implements WorkspaceFile {
  public readonly uri: string;
  public readonly languageId: string;
  public version: number;
  public doc: Text;
  public readonly view: EditorView;

  constructor(uri: string, languageId: string, version: number, view: EditorView) {
    this.uri = uri;
    this.languageId = languageId;
    this.version = version;
    this.doc = view.state.doc;
    this.view = view;
  }

  public getView(): EditorView {
    return this.view;
  }
}

/**
 * Workspace that tolerates a file being re-bound to a new view.
 *
 * lsp-client's default workspace throws when a second view opens a URI it
 * already tracks. That happens here when an editor tab rebuilds its view
 * (reload, SVG source toggle) while the old plugin's destroy has not run yet.
 * The newest view wins: the old binding is closed on the server and the new
 * one reopened, and a late closeFile from the old view is ignored.
 */
class TabWorkspace extends Workspace {
  public files: TabWorkspaceFile[] = [];
  private readonly versions = new Map<string, number>();
  private readonly display: (uri: string) => Promise<unknown>;

  constructor(client: LSPClient, display: (uri: string) => Promise<unknown>) {
    super(client);
    this.display = display;
  }

  public override getFile(uri: string): WorkspaceFile | null {
    return this.files.find((f) => sameFileUri(f.uri, uri)) ?? null;
  }

  public syncFiles(): readonly WorkspaceFileUpdate[] {
    const result: WorkspaceFileUpdate[] = [];
    for (const file of this.files) {
      const plugin = LSPPlugin.get(file.view);
      if (!plugin) continue;
      const changes = plugin.unsyncedChanges;
      if (changes.empty) continue;
      result.push({ changes, file, prevDoc: file.doc });
      file.doc = file.view.state.doc;
      file.version = this.nextVersion(file.uri);
      plugin.clear();
    }
    return result;
  }

  public openFile(uri: string, languageId: string, view: EditorView): void {
    const existing = this.files.find((f) => f.uri === uri);
    if (existing) {
      if (existing.view === view) return;
      this.files = this.files.filter((f) => f !== existing);
      this.client.didClose(uri);
    }
    const file = new TabWorkspaceFile(uri, languageId, this.nextVersion(uri), view);
    this.files.push(file);
    this.client.didOpen(file);
  }

  public closeFile(uri: string, view: EditorView): void {
    const file = this.files.find((f) => f.uri === uri);
    if (!file || file.view !== view) return; // Superseded by a newer view.
    this.files = this.files.filter((f) => f !== file);
    this.client.didClose(uri);
  }

  public override async displayFile(uri: string): Promise<EditorView | null> {
    const view = await this.display(uri);
    return isEditorView(view) ? view : null;
  }

  private nextVersion(uri: string): number {
    const next = (this.versions.get(uri) ?? -1) + 1;
    this.versions.set(uri, next);
    return next;
  }
}

function isEditorView(value: unknown): value is EditorView {
  return Boolean(value && typeof value === "object" && "state" in value && "dispatch" in value);
}

interface DefinitionTarget {
  uri: string;
  range: LspRange;
}

function isLspRange(value: unknown): value is LspRange {
  if (!value || typeof value !== "object") return false;
  return "start" in value && "end" in value;
}

/** Extracts the first target URI and range from a Location, Location[], or LocationLink[] response. */
function extractDefinitionTarget(response: unknown): DefinitionTarget | null {
  const first = Array.isArray(response) ? response[0] : response;
  if (!first || typeof first !== "object") return null;
  if ("targetUri" in first && typeof first.targetUri === "string") {
    const selRange = "targetSelectionRange" in first ? first.targetSelectionRange : null;
    const fullRange = "targetRange" in first ? first.targetRange : null;
    const range = isLspRange(selRange) ? selRange : isLspRange(fullRange) ? fullRange : null;
    if (range) return { uri: first.targetUri, range };
  }
  if ("uri" in first && typeof first.uri === "string" && "range" in first && isLspRange(first.range)) {
    return { uri: first.uri, range: first.range };
  }
  return null;
}

function hasPrimaryJumpModifier(ev: {
  metaKey: boolean;
  ctrlKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}, isMac: boolean): boolean {
  if (ev.altKey || ev.shiftKey) return false;
  return isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey;
}

function hasDefinitionProvider(view: EditorView): boolean {
  const plugin = LSPPlugin.get(view);
  return Boolean(plugin?.client.serverCapabilities?.definitionProvider);
}

/**
 * Enables Cmd-click (macOS) / Ctrl-click (Windows/Linux) jump to definition,
 * plus a pointer cursor cue while the modifier is held over an LSP editor.
 */
function cmdClickDefinitionExtension(): Extension {
  const isMac = clientIsMac(typeof navigator !== "undefined" ? navigator.userAgent : "");

  const modHoverPlugin = ViewPlugin.fromClass(
    class {
      private readonly view: EditorView;
      private readonly win: Window | null;
      private pointerOver = false;
      private modHeld = false;

      constructor(view: EditorView) {
        this.view = view;
        this.win = view.dom.ownerDocument.defaultView;
        this.view.dom.addEventListener("mouseenter", this.onPointerMove);
        this.view.dom.addEventListener("mousemove", this.onPointerMove);
        this.view.dom.addEventListener("mouseleave", this.onMouseLeave);
        this.view.dom.addEventListener("keydown", this.onKeyChange);
        this.view.dom.addEventListener("keyup", this.onKeyChange);
        this.view.dom.addEventListener("blur", this.onBlur);
        this.win?.addEventListener("keydown", this.onKeyChange);
        this.win?.addEventListener("keyup", this.onKeyChange);
        this.win?.addEventListener("blur", this.onBlur);
      }

      private readonly onPointerMove = (ev: MouseEvent): void => {
        this.pointerOver = true;
        this.modHeld = hasPrimaryJumpModifier(ev, isMac);
        this.syncClass();
      };

      private readonly onMouseLeave = (): void => {
        this.pointerOver = false;
        this.syncClass();
      };

      private readonly onKeyChange = (ev: KeyboardEvent): void => {
        this.modHeld = hasPrimaryJumpModifier(ev, isMac);
        this.syncClass();
      };

      private readonly onBlur = (): void => {
        this.modHeld = false;
        this.syncClass();
      };

      private syncClass(): void {
        const active = this.pointerOver && this.modHeld && hasDefinitionProvider(this.view);
        this.view.dom.classList.toggle(MOD_HOVER_CLASS, active);
      }

      public destroy(): void {
        this.view.dom.classList.remove(MOD_HOVER_CLASS);
        this.view.dom.removeEventListener("mouseenter", this.onPointerMove);
        this.view.dom.removeEventListener("mousemove", this.onPointerMove);
        this.view.dom.removeEventListener("mouseleave", this.onMouseLeave);
        this.view.dom.removeEventListener("keydown", this.onKeyChange);
        this.view.dom.removeEventListener("keyup", this.onKeyChange);
        this.view.dom.removeEventListener("blur", this.onBlur);
        this.win?.removeEventListener("keydown", this.onKeyChange);
        this.win?.removeEventListener("keyup", this.onKeyChange);
        this.win?.removeEventListener("blur", this.onBlur);
      }
    },
  );

  const clickHandler = EditorView.domEventHandlers({
    mousedown(ev, view) {
      if (ev.button !== 0 || !hasPrimaryJumpModifier(ev, isMac)) return false;
      const plugin = LSPPlugin.get(view);
      if (!plugin || !plugin.client.serverCapabilities?.definitionProvider) return false;
      const pos = view.posAtCoords({ x: ev.clientX, y: ev.clientY });
      if (pos === null) return false;

      // Prevent CodeMirror's allowMultipleSelections from adding a second cursor.
      ev.preventDefault();
      plugin.client.sync();

      void plugin.client
        .withMapping(async (mapping) => {
          const response = await plugin.client.request<
            { textDocument: { uri: string }; position: LspPosition },
            unknown
          >("textDocument/definition", {
            textDocument: { uri: plugin.uri },
            position: plugin.toPosition(pos),
          });
          const target = extractDefinitionTarget(response);
          if (!target) return;

          const sameFile = sameFileUri(target.uri, plugin.uri);
          const targetView = sameFile
            ? view
            : await plugin.client.workspace.displayFile(target.uri);
          if (!targetView) return;

          let rawOffset: number;
          if (mapping.getMapping(target.uri)) {
            try {
              rawOffset = mapping.mapPosition(target.uri, target.range.start);
            } catch {
              rawOffset = clampLspPositionToOffset(targetView.state.doc, target.range.start);
            }
          } else {
            rawOffset = clampLspPositionToOffset(targetView.state.doc, target.range.start);
          }
          const offset = Math.max(0, Math.min(rawOffset, targetView.state.doc.length));
          targetView.dispatch({
            selection: { anchor: offset },
            effects: EditorView.scrollIntoView(offset, { y: "center" }),
            userEvent: "select.definition",
          });
          targetView.focus();
        })
        .catch((err: unknown) => {
          plugin.reportError("Find definition failed", err);
        });

      return true;
    },
  });

  return [modHoverPlugin, clickHandler];
}

function buildRenameHost(init: LspClientInit): LspRenameHost {
  return {
    rootUri: init.rootUri,
    getOpenFile(relPath: string) {
      const snap = init.getOpenFile(relPath);
      if (!snap) return null;
      return {
        view: isEditorView(snap.view) ? snap.view : null,
        readOnly: snap.readOnly,
        lspTooLarge: snap.lspTooLarge,
      };
    },
    async openFile(relPath: string): Promise<EditorView | null> {
      const view = await init.openFile(relPath);
      return isEditorView(view) ? view : null;
    },
    showNotice: (message, isError) => init.showNotice(message, isError),
  };
}

function buildReferencesHost(init: LspClientInit): LspReferencesHost {
  return {
    rootUri: init.rootUri,
    getOpenView(relPath: string): EditorView | null {
      const snap = init.getOpenFile(relPath);
      return snap && isEditorView(snap.view) ? snap.view : null;
    },
    async readFilePreview(relPath: string, maxBytes: number): Promise<string | null> {
      const res = await rpc.fsRead({
        ref: init.ref,
        path: relPath,
        offset: 0,
        length: maxBytes,
      });
      if (res.binary || res.encoding !== "utf-8" || typeof res.text !== "string") {
        return null;
      }
      return res.text;
    },
    showNotice: (message, isError) => init.showNotice(message, isError),
  };
}

/** Client extensions: diagnostics, completion, hover, signatures, formatting, rename, jump, references. */
function clientExtensions(init: LspClientInit): readonly (Extension | LSPClientExtension)[] {
  const renameHost = buildRenameHost(init);
  const refsHost = buildReferencesHost(init);
  return [
    serverDiagnostics(),
    serverCompletion(),
    hoverTooltips(),
    signatureHelp(),
    lspReferencesPanelExtension,
    cmdClickDefinitionExtension(),
    keymap.of([
      ...jumpToDefinitionKeymap,
      ...lspFindReferencesKeymap(refsHost),
      ...lspFormatKeymap,
      ...lspRenameKeymap(renameHost),
    ]),
  ];
}

/**
 * Builds a fresh LSPClient per session start. lsp-client's disconnect()
 * leaves the old transport attached and a never-settling initializing
 * promise, so clients are never reused across restarts.
 */
function createClient(init: LspClientInit): LspClientHandle {
  const client = new LSPClient({
    rootUri: init.rootUri,
    timeout: LSP_REQUEST_TIMEOUT_MS,
    sanitizeHTML: sanitizeLspHtml,
    workspace: (c) => new TabWorkspace(c, init.displayFile),
    extensions: clientExtensions(init),
  });
  return {
    connect(transport: RelayTransport): Promise<void> {
      client.connect(transport);
      return client.initializing.then(() => undefined);
    },
    extensionFor(uri: string, languageId: string): unknown {
      return client.plugin(uri, languageId);
    },
    sync(): void {
      client.sync();
    },
    disconnect(): void {
      client.disconnect();
    },
  };
}

export interface EditorLspManagerOptions {
  supported: boolean;
  panelOpen: boolean;
}

/** Creates the window-wide manager and wires it to the daemon event stream. */
export function createEditorLspManager(opts: EditorLspManagerOptions): LspSessionManager {
  const manager = new LspSessionManager({
    api: {
      start: (params) => rpc.lspStart(params),
      send: (params) => rpc.lspSend(params),
      stop: (params) => rpc.lspStop(params),
    },
    createClient,
    supported: opts.supported,
    panelOpen: opts.panelOpen,
  });
  rpc.onDaemonEvent((ev) => manager.handleEvent(ev));
  rpc.onReconnected(() => manager.handleReconnected());
  return manager;
}
