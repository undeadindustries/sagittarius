// Pure helpers for multi-window Desktop modes ("all", "project", "chat") so
// project filtering, native window titles, and shell layout attributes can be
// unit-tested in Node without a DOM.

import type { ProjectRef, WindowKind, WindowSpec } from "./types.ts";

/** Returns the normalized window mode attribute placed on `.sag-shell`. */
export function shellWindowModeAttr(spec: WindowSpec | null | undefined): WindowKind {
  if (spec?.kind === "project" || spec?.kind === "chat") {
    return spec.kind;
  }
  return "all";
}

/**
 * Extracts the native window identifier from `window.location.search`
 * (for example `"/?window=win-1"` -> `"win-1"`), or `""` when absent.
 */
export function parseWindowNameFromSearch(search: string): string {
  if (!search) return "";
  const params = new URLSearchParams(search);
  return (params.get("window") ?? "").trim();
}

/**
 * Defense-in-depth window filter for Wails events: allows app-wide broadcasts
 * (`eventSender` omitted/empty) and events addressed to this window's
 * `?window=<name>` hint, while ignoring events stamped for another window.
 */
export function isWindowTargetedEventForSelf(
  windowHint: string,
  eventSender: string | undefined,
): boolean {
  const self = windowHint.trim();
  const sender = (eventSender ?? "").trim();
  if (!self || !sender) {
    return true;
  }
  return sender === self;
}

const SESSION_CREATION_MENU_ACTIONS = new Set<string>([
  "new-session",
  "new-temp-session",
  "new-general-session",
  "new-temp-general-session",
]);

/**
 * Reports whether `pendingMenuActions` already includes an explicit session
 * creation action, so startup project selection does not also resume or create
 * a second session beforehand.
 */
export function hasPendingSessionCreationAction(
  actions: readonly string[] | null | undefined,
): boolean {
  if (!actions || actions.length === 0) return false;
  return actions.some((action) => SESSION_CREATION_MENU_ACTIONS.has(action.trim()));
}

/**
 * Rebinds a scoped `"project"` or `"chat"` window's root/hostId when the daemon
 * canonicalizes a startup path (such as resolving a symlink), leaving `"all"`
 * windows untouched.
 */
export function rebindScopedWindowSpecRoot(
  spec: WindowSpec,
  canonicalRoot: string,
  canonicalHostId = "",
): WindowSpec {
  if (spec.kind !== "project" && spec.kind !== "chat") {
    return spec;
  }
  const nextRoot = canonicalRoot.trim();
  if (!nextRoot) {
    return spec;
  }
  const effHost = canonicalHostId.trim() || (spec.hostId ?? "");
  if (spec.root === nextRoot && (spec.hostId ?? "") === effHost) {
    return spec;
  }
  return {
    name: spec.name,
    kind: spec.kind,
    root: nextRoot,
    ...(effHost ? { hostId: effHost } : {}),
    ...(spec.sessionId ? { sessionId: spec.sessionId } : {}),
  };
}

/**
 * Filters sidebar projects according to the window's scope:
 * - "all": returns all projects untouched.
 * - "project": returns only the pinned (hostId, root) project (synthesizing a
 *   minimal ProjectRef if the project list has not caught up yet).
 * - "chat": returns an empty list because the left sidebar is hidden.
 */
export function filterProjectsForWindow(
  projects: readonly ProjectRef[],
  spec: WindowSpec | null | undefined,
): ProjectRef[] {
  const kind = shellWindowModeAttr(spec);
  if (kind === "chat") {
    return [];
  }
  if (kind === "project" && spec?.root) {
    const wantHost = spec.hostId ?? "";
    const matched = projects.filter(
      (p) => (p.hostId ?? "") === wantHost && p.root === spec.root,
    );
    if (matched.length > 0) {
      return matched;
    }
    return [
      {
        root: spec.root,
        ...(wantHost ? { hostId: wantHost } : {}),
        sessions: 0,
      },
    ];
  }
  return [...projects];
}

/**
 * Computes the native OS window title bar text for the active window scope,
 * project label, and conversation title.
 */
export function computeWindowTitle(
  spec: WindowSpec | null | undefined,
  projectLabel: string,
  sessionTitle: string,
): string {
  const kind = shellWindowModeAttr(spec);
  const proj = projectLabel.trim();
  const chat = sessionTitle.trim();
  if (kind === "chat") {
    if (chat && proj) return `${chat} · ${proj} — Sagittarius`;
    if (chat) return `${chat} — Sagittarius`;
    if (proj) return `${proj} — Sagittarius`;
    return "Sagittarius";
  }
  if (kind === "project") {
    return proj ? `${proj} — Sagittarius` : "Sagittarius";
  }
  return proj ? `${proj} — Sagittarius` : "Sagittarius";
}
