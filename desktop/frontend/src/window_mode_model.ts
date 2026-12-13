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
