// Pure helpers that turn remote probe results and version skew errors into
// UI copy. They live apart from the DOM code so node tests can cover every
// branch of the install / update decision without a browser.

import type {
  PermissionErrorData,
  RemoteHostItem,
  RemoteSkewData,
  RemoteTestResult,
} from "./types.ts";

/**
 * JSON-RPC code the daemon returns when a remote host's Sagittarius binary
 * is missing or does not match this app (protocol.ErrCodeHostVersionSkew).
 */
export const HOST_VERSION_SKEW_CODE = -32011;

/**
 * JSON-RPC code the daemon returns on filesystem or workspace permission
 * failures (protocol.ErrCodePermissionDenied).
 */
export const PERMISSION_DENIED_CODE = -32009;

/** POSIX username syntax enforced by the daemon and sudo -u modal. */
export const POSIX_USERNAME_RE = /^[a-z_][a-z0-9_-]{0,31}$/;

const PERMISSION_DENIED_MSG_RE = /permission denied|\bEACCES\b|\bEPERM\b/i;

/** Binary status values mirrored from protocol.RemoteBinary*. */
export const REMOTE_BINARY_MISSING = "missing";
export const REMOTE_BINARY_OUTDATED = "outdated";
export const REMOTE_BINARY_NEWER = "newer";
export const REMOTE_BINARY_MISMATCH = "mismatch";
export const REMOTE_BINARY_CURRENT = "current";

/** Provision source values and prefixes mirrored from internal/remote/probe.go. */
const SOURCE_REMOTE_PATH = "remote-path";
const SOURCE_LOCAL_REQUIRED = "local-binary-required";
const SOURCE_LOCAL_PREFIX = "local:";

/** Visual tone of a status card, mapped to Bootstrap alert classes by callers. */
export type StatusTone = "success" | "warning" | "danger";

/** Display model for one Test result. */
export interface TestSummary {
  tone: StatusTone;
  headline: string;
  details: string[];
  /** Show an Install / Update button alongside Cancel. */
  canInstall: boolean;
  installLabel: string;
  /** Explains how to fix a stale or missing binary that Install cannot fix. */
  guidance: string;
}

/** Display model for the prompt shown when opening a project hits skew. */
export interface SkewPrompt {
  title: string;
  body: string;
  /** Empty when nothing can be installed. */
  installLabel: string;
  /** True when the user can bypass skew and connect to the existing remote binary. */
  canAcceptSkew: boolean;
  /** True when installing would downgrade a newer remote host. */
  installIsDestructive: boolean;
}

/**
 * Derives the binary status, falling back to the older needsProvision flag
 * so a GUI talking to a daemon that predates binaryStatus still works.
 */
export function binaryStatusOf(res: RemoteTestResult): string {
  if (res.binaryStatus) return res.binaryStatus;
  if (!res.needsProvision) return REMOTE_BINARY_CURRENT;
  return res.remoteBinaryPath ? REMOTE_BINARY_OUTDATED : REMOTE_BINARY_MISSING;
}

/** Tells the user how to get a matching binary when Install cannot. */
export function notInstallableGuidance(source: string | undefined): string {
  const s = source ?? "";
  if (s === SOURCE_REMOTE_PATH) {
    return "This host uses a custom binary path. Update that binary yourself, or clear Sagittarius Binary Path in Edit so Sagittarius can manage it.";
  }
  if (s.startsWith(SOURCE_LOCAL_PREFIX)) {
    return `The file ${s.slice(SOURCE_LOCAL_PREFIX.length)} was not found on this computer. Check Sagittarius Binary Path in Edit.`;
  }
  if (s === SOURCE_LOCAL_REQUIRED) {
    return `This is a local development build without a bundled remote binary. Rebuild with "make desktop-app" (or "make remote-binaries"), or set Sagittarius Binary Path to local:/path/to/sagittarius.`;
  }
  return "No matching Sagittarius build is available to install.";
}

function versionPairSuffix(
  remoteVersion: string | undefined,
  clientVersion: string | undefined,
): string {
  const r = remoteVersion?.trim() ?? "";
  const c = clientVersion?.trim() ?? "";
  if (r && c && r !== c) return ` (${r} vs local ${c})`;
  if (r) return ` (${r})`;
  return "";
}

function skewWarningSentence(
  status: string,
  hostName: string,
  remoteVersion?: string,
  clientVersion?: string,
): string {
  if (status === REMOTE_BINARY_MISSING) {
    return `Sagittarius needs to be installed on remote ${hostName}.`;
  }
  const pair = versionPairSuffix(remoteVersion, clientVersion);
  if (status === REMOTE_BINARY_NEWER) {
    return `${hostName} is running a newer version of Sagittarius${pair}. Update Sagittarius on this machine instead.`;
  }
  if (status === REMOTE_BINARY_MISMATCH) {
    return `${hostName} is running a different build of Sagittarius${pair}.`;
  }
  return `${hostName} is running an older version of Sagittarius${pair}.`;
}

function skewInstallVerb(status: string): string {
  switch (status) {
    case REMOTE_BINARY_MISSING:
      return "Install";
    case REMOTE_BINARY_NEWER:
      return "Downgrade Remote";
    case REMOTE_BINARY_MISMATCH:
      return "Sync to Local Build";
    default:
      return "Update";
  }
}

function skewDialogTitle(status: string): string {
  switch (status) {
    case REMOTE_BINARY_MISSING:
      return "Install Sagittarius";
    case REMOTE_BINARY_NEWER:
      return "Remote Sagittarius Is Newer";
    case REMOTE_BINARY_MISMATCH:
      return "Sagittarius Version Mismatch";
    default:
      return "Update Sagittarius";
  }
}

/** Copy for an in-flight, succeeded, or failed remote provisioning action. */
export interface ProvisionOutcome {
  inProgressText: string;
  successNote: string;
  errorPrefix: string;
}

/**
 * Returns status-specific provisioning copy so installing, updating,
 * downgrading, and syncing dev builds each report the action that ran.
 */
export function describeProvisionOutcome(
  prevStatus: string | undefined,
  hostName: string,
): ProvisionOutcome {
  switch (prevStatus) {
    case REMOTE_BINARY_OUTDATED:
      return {
        inProgressText: `Updating Sagittarius on ${hostName}...`,
        successNote: `Updated Sagittarius on ${hostName}.`,
        errorPrefix: "Update",
      };
    case REMOTE_BINARY_NEWER:
      return {
        inProgressText: `Downgrading Sagittarius on ${hostName}...`,
        successNote: `Downgraded Sagittarius on ${hostName}.`,
        errorPrefix: "Downgrade",
      };
    case REMOTE_BINARY_MISMATCH:
      return {
        inProgressText: `Syncing Sagittarius on ${hostName}...`,
        successNote: `Synced Sagittarius on ${hostName}.`,
        errorPrefix: "Sync",
      };
    default:
      return {
        inProgressText: `Installing Sagittarius on ${hostName}...`,
        successNote: `Installed Sagittarius on ${hostName}.`,
        errorPrefix: "Install",
      };
  }
}

/** Builds the status card for a Test result. */
export function describeTestResult(res: RemoteTestResult, hostName: string): TestSummary {
  if (!res.ok) {
    return {
      tone: "danger",
      headline: `Could not connect to ${hostName}.`,
      details: [res.error || "The SSH check failed."],
      canInstall: false,
      installLabel: "",
      guidance: "",
    };
  }
  const status = binaryStatusOf(res);
  if (status === REMOTE_BINARY_CURRENT) {
    const details: string[] = [];
    const os = res.os?.trim() ?? "";
    const arch = res.arch?.trim() ?? "";
    const platform = os && arch ? `${os}/${arch}` : os || arch;
    const version = res.remoteVersion?.trim() ?? "";
    if (platform && version) {
      details.push(`${platform} · ${version}`);
    } else if (platform) {
      details.push(platform);
    } else if (version) {
      details.push(version);
    }
    const binaryPath = res.remoteBinaryPath?.trim() ?? "";
    if (binaryPath) {
      details.push(binaryPath);
    }
    return {
      tone: "success",
      headline: `Sagittarius is up to date on ${hostName}.`,
      details,
      canInstall: false,
      installLabel: "",
      guidance: "",
    };
  }
  const canInstall = res.installable === true;
  return {
    tone: "warning",
    headline: skewWarningSentence(status, hostName, res.remoteVersion, res.clientVersion),
    details: [],
    canInstall,
    installLabel: skewInstallVerb(status),
    guidance: canInstall ? "" : notInstallableGuidance(res.provisionSource),
  };
}

function asRecord(v: unknown): Record<string, unknown> | null {
  if (typeof v === "string") {
    try {
      return asRecord(JSON.parse(v));
    } catch {
      return null;
    }
  }
  return v !== null && typeof v === "object" ? (v as Record<string, unknown>) : null;
}

function optString(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

/**
 * Extracts RemoteSkewData from a rejected bridge call. Wails puts the Go
 * error's JSON (the JSON-RPC error object) in err.cause, either parsed or as
 * a string, so both shapes are accepted. Returns null for any other error.
 */
export function parseSkewError(err: unknown): RemoteSkewData | null {
  const outer = asRecord(err);
  const rpcErr = asRecord(outer?.["cause"]) ?? outer;
  if (!rpcErr || rpcErr["code"] !== HOST_VERSION_SKEW_CODE) return null;
  const data = asRecord(rpcErr["data"]);
  if (!data) return null;
  const hostId = optString(data["hostId"]);
  const reason = optString(data["reason"]);
  if (!hostId || !reason) return null;
  return {
    hostId,
    reason,
    remoteVersion: optString(data["remoteVersion"]),
    clientVersion: optString(data["clientVersion"]),
    os: optString(data["os"]),
    arch: optString(data["arch"]),
    provisionSource: optString(data["provisionSource"]),
    installable: data["installable"] === true,
  };
}

/** Builds the open-project prompt for a version skew error. */
export function skewPrompt(data: RemoteSkewData, hostName: string): SkewPrompt {
  const missing = data.reason === REMOTE_BINARY_MISSING;
  const newer = data.reason === REMOTE_BINARY_NEWER;
  const lines = [
    skewWarningSentence(data.reason, hostName, data.remoteVersion, data.clientVersion),
  ];
  if (!data.installable) {
    lines.push(notInstallableGuidance(data.provisionSource));
  }
  return {
    title: skewDialogTitle(data.reason),
    body: lines.join("\n\n"),
    installLabel: data.installable ? skewInstallVerb(data.reason) : "",
    canAcceptSkew: !missing,
    installIsDestructive: newer,
  };
}

/**
 * Finds an already-configured host matching an ~/.ssh/config alias by profile
 * ID or SSH destination so add-host chips select it rather than colliding.
 */
export function findExistingHostForAlias(
  alias: string,
  hosts: readonly RemoteHostItem[],
): RemoteHostItem | undefined {
  const needle = alias.trim();
  if (!needle) return undefined;
  return hosts.find((h) => h.id === needle || h.ssh.trim() === needle);
}

/** Reports whether user is a valid lowercase POSIX username for sudo -u. */
export function isValidPosixUsername(user: string): boolean {
  return POSIX_USERNAME_RE.test(user);
}

/**
 * Extracts structured PermissionErrorData from a rejected RPC error or detects
 * plain permission-denied / EACCES / EPERM messages so the UI can offer a
 * one-click "Run as user (sudo -u)..." recovery action.
 */
export function extractPermissionDeniedInfo(err: unknown): PermissionErrorData | null {
  const outer = asRecord(err);
  const rpcErr = asRecord(outer?.["cause"]) ?? outer;
  const data = asRecord(rpcErr?.["data"]) ?? (outer?.["kind"] === "permission" ? outer : null);
  if (data) {
    const kind = optString(data["kind"]);
    const suggestedUser = optString(data["suggestedUser"]);
    const path = optString(data["path"]);
    const root = optString(data["root"]);
    const hostId = optString(data["hostId"]);
    if (
      kind === "permission" ||
      (rpcErr?.["code"] === PERMISSION_DENIED_CODE && Boolean(suggestedUser))
    ) {
      return {
        kind: "permission",
        ...(path ? { path } : {}),
        ...(suggestedUser ? { suggestedUser } : {}),
        ...(root ? { root } : {}),
        ...(hostId ? { hostId } : {}),
      };
    }
  }
  const msg =
    typeof err === "string"
      ? err
      : err instanceof Error
        ? err.message
        : typeof rpcErr?.["message"] === "string"
          ? rpcErr["message"]
          : typeof outer?.["message"] === "string"
            ? outer["message"]
            : "";
  if (msg && PERMISSION_DENIED_MSG_RE.test(msg)) {
    return { kind: "permission" };
  }
  return null;
}
