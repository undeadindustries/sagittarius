/**
 * File-extension to LSP languageId mapping for the desktop editor.
 *
 * This module lives in the base bundle on purpose: the editor consults it on
 * every file open to decide whether the (lazy) language-server chunk is worth
 * loading at all. It must stay tiny and dependency-free.
 */

/** Extension (lowercase, no dot) to LSP `languageId`. Mirrors pkg/protocol LSPStartParams docs. */
const LANGUAGE_ID_BY_EXTENSION: ReadonlyMap<string, string> = new Map([
  ["go", "go"],
  ["py", "python"],
  ["ts", "typescript"],
  ["tsx", "typescriptreact"],
  ["js", "javascript"],
  ["mjs", "javascript"],
  ["cjs", "javascript"],
  ["jsx", "javascriptreact"],
  ["rs", "rust"],
  ["c", "c"],
  ["h", "c"],
  ["cpp", "cpp"],
  ["cc", "cpp"],
  ["hpp", "cpp"],
  ["java", "java"],
]);

/**
 * LanguageIds that the daemon serves from one language-server process. The
 * daemon keys editor sessions by (workspace, server command), so opening a
 * .ts and a .js file returns the same sessionId. The frontend must share one
 * client per server too: a second client on the same session would make the
 * daemon close the first client's documents.
 */
const SERVER_GROUP_BY_LANGUAGE_ID: ReadonlyMap<string, string> = new Map([
  ["typescript", "typescript"],
  ["typescriptreact", "typescript"],
  ["javascript", "typescript"],
  ["javascriptreact", "typescript"],
  ["c", "clangd"],
  ["cpp", "clangd"],
]);

/** Returns the server group a languageId shares a session with (itself when ungrouped). */
export function lspServerGroup(languageId: string): string {
  return SERVER_GROUP_BY_LANGUAGE_ID.get(languageId) ?? languageId;
}

/**
 * Largest document, in bytes of JSON-escaped UTF-8, the editor hands to a
 * language server. The daemon caps one client message at 2 MiB
 * (transport.ts MAX_LSP_CLIENT_MESSAGE_BYTES); a didOpen or full-text
 * didChange carries the whole buffer plus a small envelope (URI, version,
 * languageId), which the 64 KiB margin covers.
 */
export const MAX_LSP_DOC_WIRE_BYTES = 2 * 1024 * 1024 - 64 * 1024;

/**
 * Upper bound of wire bytes per UTF-16 code unit: a control character or a
 * lone surrogate is escaped as \uXXXX (6 bytes). Documents shorter than
 * MAX_LSP_DOC_WIRE_BYTES / this always fit, so the exact count is skipped.
 */
const MAX_WIRE_BYTES_PER_UNIT = 6;

/** Status shown when a document is too big to send to its language server. */
export const LSP_TOO_LARGE_STATUS = { kind: "muted", text: "File too large for language features" } as const;

/**
 * Size of `text` once JSON.stringify-escaped and UTF-8 encoded, which is how
 * lsp-client puts document text on the wire. Counts without allocating, so
 * it can run on edits.
 */
export function lspWireBytes(text: string): number {
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const c = text.charCodeAt(i);
    if (c === 0x22 || c === 0x5c) bytes += 2; // \" and \\
    else if (c < 0x20) bytes += c === 0x08 || c === 0x09 || c === 0x0a || c === 0x0c || c === 0x0d ? 2 : 6;
    else if (c < 0x80) bytes += 1;
    else if (c < 0x800) bytes += 2;
    else if (c >= 0xd800 && c <= 0xdbff) {
      const next = i + 1 < text.length ? text.charCodeAt(i + 1) : 0;
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4; // A valid pair is one 4-byte code point.
        i++;
      } else {
        bytes += 6; // JSON.stringify escapes lone surrogates as \uXXXX.
      }
    } else if (c >= 0xdc00 && c <= 0xdfff) bytes += 6;
    else bytes += 3;
  }
  return bytes;
}

/**
 * Whether a document fits in one LSP message. `chunks` must cover the whole
 * document (a CodeMirror Text iterates by line, which never splits a
 * surrogate pair); it is only walked when the length alone cannot decide.
 */
export function lspDocFits(length: number, chunks: Iterable<string>): boolean {
  if (length * MAX_WIRE_BYTES_PER_UNIT <= MAX_LSP_DOC_WIRE_BYTES) return true;
  if (length > MAX_LSP_DOC_WIRE_BYTES) return false; // Every unit costs at least one byte.
  let bytes = 0;
  for (const chunk of chunks) {
    bytes += lspWireBytes(chunk);
    if (bytes > MAX_LSP_DOC_WIRE_BYTES) return false;
  }
  return true;
}

/** Returns the LSP languageId for a workspace-relative path, or null when unsupported. */
export function lspLanguageIdForPath(relPath: string): string | null {
  const slash = Math.max(relPath.lastIndexOf("/"), relPath.lastIndexOf("\\"));
  const base = relPath.slice(slash + 1);
  const dot = base.lastIndexOf(".");
  // Dotfiles such as ".go" have no extension in the usual sense.
  if (dot <= 0 || dot === base.length - 1) return null;
  return LANGUAGE_ID_BY_EXTENSION.get(base.slice(dot + 1).toLowerCase()) ?? null;
}
