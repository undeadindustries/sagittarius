import type { UpdateSudoInfo } from "./types.ts";

const SAFE_BARE_PATH_RE = /^[A-Za-z0-9_./-]+$/;

function isMacAppBundlePath(path: string): boolean {
  const parts = path.split("/");
  for (let i = 0; i + 1 < parts.length; i += 1) {
    const cur = parts[i] ?? "";
    const next = parts[i + 1] ?? "";
    if (cur.toLowerCase().endsWith(".app") && next.toLowerCase() === "contents") {
      return true;
    }
  }
  return false;
}

/**
 * Quotes a POSIX path safely for interactive shell execution, escaping any
 * embedded single quotes.
 */
export function shellQuotePosix(arg: string): string {
  if (SAFE_BARE_PATH_RE.test(arg)) {
    return arg;
  }
  return `'${arg.replace(/'/g, "'\\''")}'`;
}

/**
 * Validates a `/update install` target path and formats a safe interactive
 * `sudo -- <targetPath> --self-update` shell command, or returns null when the
 * path is relative, malformed, inside a macOS `.app` bundle, or not named
 * `sagittarius`.
 */
export function buildSudoUpdateCommand(targetPath: string): string | null {
  const trimmed = targetPath.trim();
  if (!trimmed || !trimmed.startsWith("/")) {
    return null;
  }
  if (/[\x00\r\n]/.test(trimmed)) {
    return null;
  }
  if (isMacAppBundlePath(trimmed)) {
    return null;
  }
  const normalized = trimmed.replace(/\/+$/, "");
  const lastSlash = normalized.lastIndexOf("/");
  const base = lastSlash >= 0 ? normalized.slice(lastSlash + 1) : normalized;
  if (base !== "sagittarius") {
    return null;
  }
  return `sudo -- ${shellQuotePosix(normalized)} --self-update`;
}

/**
 * Reports whether the active workspace's integrated Terminal tab executes on
 * the same non-Windows host as the binary needing elevated self-update.
 */
export function canRunSudoUpdateInTerminal(
  info: UpdateSudoInfo,
  opts: { workspaceRoot: string; workspaceHostId: string; hostIsWindows: boolean },
): boolean {
  if (!opts.workspaceRoot.trim() || opts.hostIsWindows) {
    return false;
  }
  const isRemoteWorkspace = Boolean(opts.workspaceHostId.trim());
  if (Boolean(info.remote) !== isRemoteWorkspace) {
    return false;
  }
  return buildSudoUpdateCommand(info.targetPath) !== null;
}
