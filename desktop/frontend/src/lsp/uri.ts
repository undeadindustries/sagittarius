/**
 * file:// URI helpers for the editor language-server client.
 *
 * The daemon reports the workspace root as a file:// URI (rootUri) and
 * confines every document URI to it. Remote (SSH) workspaces report a remote
 * absolute path, so these helpers never consult the local filesystem: they are
 * pure string transforms with strict percent-encoding and traversal checks.
 */

const FILE_SCHEME = "file://";
const WINDOWS_DRIVE_PATH = /^\/[A-Za-z]:(?:\/|$)/;

/** Splits a workspace-relative path into clean segments, or null when unsafe. */
function relSegments(relPath: string): string[] | null {
  const clean = relPath.replace(/\\/g, "/").replace(/^\/+|\/+$/g, "");
  if (!clean) return null;
  const segments = clean.split("/");
  for (const seg of segments) {
    if (seg === "" || seg === "." || seg === ".." || seg.includes("\0")) return null;
  }
  return segments;
}

/**
 * Builds the document URI for a workspace-relative path under rootUri. Each
 * segment is percent-encoded independently so spaces, '#', '?', '%' and
 * non-ASCII names survive the round trip; returns null for traversal or empty
 * paths, which must never reach the server.
 */
export function relPathToUri(rootUri: string, relPath: string): string | null {
  if (!rootUri.startsWith(FILE_SCHEME)) return null;
  const segments = relSegments(relPath);
  if (!segments) return null;
  const base = rootUri.replace(/\/+$/, "");
  return `${base}/${segments.map((s) => encodeURIComponent(s)).join("/")}`;
}

/**
 * Decodes the path of a file:// URI into a normalized absolute path (forward
 * slashes, lowercase Windows drive letter). Returns null for non-file URIs,
 * remote authorities, malformed escapes, or segments that decode to a path
 * separator (an encoded "/" would let a URI smuggle traversal past checks).
 */
export function fileUriPath(uri: string): string | null {
  if (!uri.startsWith(FILE_SCHEME)) return null;
  let rest = uri.slice(FILE_SCHEME.length);
  const cut = rest.search(/[?#]/);
  if (cut >= 0) rest = rest.slice(0, cut);
  const slash = rest.indexOf("/");
  const authority = slash < 0 ? rest : rest.slice(0, slash);
  if (authority !== "" && authority.toLowerCase() !== "localhost") return null;
  const rawPath = slash < 0 ? "/" : rest.slice(slash);
  const decoded: string[] = [];
  for (const raw of rawPath.split("/")) {
    let seg: string;
    try {
      seg = decodeURIComponent(raw);
    } catch {
      return null;
    }
    if (seg.includes("/") || seg.includes("\\") || seg.includes("\0")) return null;
    decoded.push(seg);
  }
  let path = decoded.join("/").replace(/\/+$/, "");
  if (path === "") path = "/";
  if (WINDOWS_DRIVE_PATH.test(path)) {
    path = `/${path.charAt(1).toLowerCase()}${path.slice(2)}`;
  }
  return path;
}

/**
 * Maps a server-provided document URI back to a workspace-relative path.
 * Returns null when the URI is outside rootUri (or is the root itself), so
 * callers can refuse to open it instead of escaping the workspace.
 */
export function uriToRelPath(rootUri: string, uri: string): string | null {
  const rootPath = fileUriPath(rootUri);
  const docPath = fileUriPath(uri);
  if (rootPath === null || docPath === null) return null;
  const prefix = rootPath === "/" ? "/" : `${rootPath}/`;
  if (!docPath.startsWith(prefix) || docPath.length <= prefix.length) return null;
  const rel = docPath.slice(prefix.length);
  return relSegments(rel) ? rel : null;
}

/** Compares two file URIs by decoded path so encoding differences do not split one document in two. */
export function sameFileUri(a: string, b: string): boolean {
  if (a === b) return true;
  const pa = fileUriPath(a);
  return pa !== null && pa === fileUriPath(b);
}

/** Human-readable path for status messages; falls back to the raw URI. */
export function displayPathForUri(uri: string): string {
  return fileUriPath(uri) ?? uri;
}
