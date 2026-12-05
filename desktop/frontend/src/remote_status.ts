// Pure helpers that turn remote probe results and version skew errors into
// UI copy. They live apart from the DOM code so node tests can cover every
// branch of the install / update decision without a browser.

import type { RemoteSkewData, RemoteTestResult } from "./types.ts";

/**
 * JSON-RPC code the daemon returns when a remote host's Sagittarius binary
 * is missing or does not match this app (protocol.ErrCodeHostVersionSkew).
 */
export const HOST_VERSION_SKEW_CODE = -32011;

/** Binary status values mirrored from protocol.RemoteBinary*. */
export const REMOTE_BINARY_MISSING = "missing";
export const REMOTE_BINARY_OUTDATED = "outdated";
export const REMOTE_BINARY_CURRENT = "current";

/** Provision source values and prefixes mirrored from internal/remote/probe.go. */
const SOURCE_RELEASE = "github-release";
const SOURCE_REMOTE_PATH = "remote-path";
const SOURCE_LOCAL_REQUIRED = "local-binary-required";
const SOURCE_LOCAL_PREFIX = "local:";
const SOURCE_LOCAL_BUILD_PREFIX = "local-build:";

/** Visual tone of a status card, mapped to Bootstrap alert classes by callers. */
export type StatusTone = "success" | "warning" | "danger";

/** Display model for one Test result. */
export interface TestSummary {
  tone: StatusTone;
  headline: string;
  details: string[];
  /** Show an Install / Update button. */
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
  /** Offer "Use installed version" (outdated binaries only). */
  allowKeep: boolean;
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

/** Describes where Install would get the binary from, in plain words. */
export function describeProvisionSource(source: string | undefined): string {
  const s = source ?? "";
  if (s === SOURCE_RELEASE) return "the matching GitHub release (checksum verified)";
  if (s.startsWith(SOURCE_LOCAL_BUILD_PREFIX)) {
    return `the build bundled with this app (${s.slice(SOURCE_LOCAL_BUILD_PREFIX.length)})`;
  }
  if (s.startsWith(SOURCE_LOCAL_PREFIX)) {
    return `the local file ${s.slice(SOURCE_LOCAL_PREFIX.length)}`;
  }
  if (s === SOURCE_REMOTE_PATH) return "a binary path you manage on the host";
  return "";
}

/** Tells the user how to get a matching binary when Install cannot. */
export function notInstallableGuidance(source: string | undefined): string {
  const s = source ?? "";
  if (s === SOURCE_REMOTE_PATH) {
    return "This host uses a binary path you manage. Update that binary yourself, or clear the binary path so Sagittarius can install its own copy.";
  }
  if (s.startsWith(SOURCE_LOCAL_PREFIX)) {
    return `The file ${s.slice(SOURCE_LOCAL_PREFIX.length)} does not exist on this Mac. Fix the binary path in Edit.`;
  }
  if (s === SOURCE_LOCAL_REQUIRED) {
    return `This is a development build with no release to download, and no matching Linux build was found next to the app. Rebuild with "make desktop-app" (or "make remote-binaries"), or set the binary path to local:/path/to/sagittarius.`;
  }
  return "No matching build is available to install.";
}

function versionLine(label: string, version: string | undefined): string {
  return `${label}: ${version || "unknown"}`;
}

function skewHeadline(status: string, remoteVersion?: string, clientVersion?: string): string {
  if (status === REMOTE_BINARY_MISSING) return "Sagittarius is not installed on this host yet.";
  if (remoteVersion && remoteVersion === clientVersion) {
    return `The host runs a different build of ${remoteVersion} than this app.`;
  }
  return `The host runs ${remoteVersion || "an unknown version"}; this app is ${clientVersion || "unknown"}.`;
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
  const details: string[] = [];
  if (res.os || res.arch) details.push(`System: ${res.os || "?"}/${res.arch || "?"}`);
  if (res.remoteBinaryPath) {
    details.push(`Installed: ${res.remoteBinaryPath} (${res.remoteVersion || "unknown version"})`);
  }
  details.push(versionLine("This app", res.clientVersion));

  if (status === REMOTE_BINARY_CURRENT) {
    return {
      tone: "success",
      headline: `Connected to ${hostName}. Sagittarius is up to date.`,
      details,
      canInstall: false,
      installLabel: "",
      guidance: "",
    };
  }
  const canInstall = res.installable === true;
  const source = describeProvisionSource(res.provisionSource);
  if (canInstall && source) details.push(`Install source: ${source}`);
  return {
    tone: "warning",
    headline: `Connected to ${hostName}. ${skewHeadline(status, res.remoteVersion, res.clientVersion)}`,
    details,
    canInstall,
    installLabel: status === REMOTE_BINARY_MISSING ? "Install" : "Update",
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
  const lines = [skewHeadline(data.reason, data.remoteVersion, data.clientVersion)];
  if (data.installable) {
    const source = describeProvisionSource(data.provisionSource);
    if (source) lines.push(`${missing ? "Install" : "Update"} copies it from ${source}.`);
  } else {
    lines.push(notInstallableGuidance(data.provisionSource));
  }
  if (!missing) {
    lines.push("You can also keep the installed version for now. Tools may fail if the versions disagree.");
  }
  return {
    title: `${missing ? "Install" : "Update"} Sagittarius on ${hostName}?`,
    body: lines.join("\n\n"),
    installLabel: data.installable ? (missing ? "Install" : "Update") : "",
    allowKeep: !missing,
  };
}
