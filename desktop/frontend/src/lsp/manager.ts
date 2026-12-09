/**
 * Lazy chunk for editor language-server features (Right Panel L2).
 *
 * Everything that pulls in @codemirror/lsp-client (and through it marked and
 * the LSP protocol types) lives behind this module, which facade.ts loads
 * with a dynamic import the first time a supported file tab opens. The base
 * bundle never contains this code.
 */

import type { Text } from "@codemirror/state";
import { type EditorView, keymap } from "@codemirror/view";
import {
  LSPClient,
  LSPPlugin,
  Workspace,
  findReferencesKeymap,
  hoverTooltips,
  jumpToDefinitionKeymap,
  serverCompletion,
  serverDiagnostics,
  signatureHelp,
  type WorkspaceFile,
} from "@codemirror/lsp-client";
import { rpc } from "../rpc.ts";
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

/**
 * Client extensions: languageServerExtensions() minus formatting and rename,
 * which the daemon's method allowlist rejects (deferred past L2).
 */
function clientExtensions() {
  return [
    serverDiagnostics(),
    serverCompletion(),
    hoverTooltips(),
    signatureHelp(),
    keymap.of([...jumpToDefinitionKeymap, ...findReferencesKeymap]),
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
    extensions: clientExtensions(),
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
