import type { FSEntry } from "./types.ts";

/** Returns true when `e` represents a directory or an in-workspace directory symlink. */
export function isEffectiveDirectory(e: Pick<FSEntry, "kind" | "target">): boolean {
  return e.kind === "dir" || (e.kind === "symlink" && e.target === "dir");
}

function isDigitCode(ch: number): boolean {
  return ch >= 48 && ch <= 57;
}

/**
 * Natural case-insensitive comparison matching Go `fsservice.NaturalLessFold`
 * (`file2.ts` < `file10.ts`) with exact-string tie-breaking.
 */
export function naturalCompareFold(a: string, b: string): number {
  if (a === b) return 0;
  let ia = 0;
  let ib = 0;
  while (ia < a.length && ib < b.length) {
    const ca = a.charCodeAt(ia);
    const cb = b.charCodeAt(ib);
    if (isDigitCode(ca) && isDigitCode(cb)) {
      let endA = ia;
      while (endA < a.length && isDigitCode(a.charCodeAt(endA))) endA++;
      let endB = ib;
      while (endB < b.length && isDigitCode(b.charCodeAt(endB))) endB++;
      const runA = a.slice(ia, endA);
      const runB = b.slice(ib, endB);
      const trimA = runA.replace(/^0+/, "");
      const trimB = runB.replace(/^0+/, "");
      if (trimA.length !== trimB.length) {
        return trimA.length < trimB.length ? -1 : 1;
      }
      if (trimA !== trimB) {
        return trimA < trimB ? -1 : 1;
      }
      if (runA.length !== runB.length) {
        return runA.length < runB.length ? -1 : 1;
      }
      ia = endA;
      ib = endB;
      continue;
    }
    const sa = a[ia]?.toLowerCase() ?? "";
    const sb = b[ib]?.toLowerCase() ?? "";
    if (sa !== sb) {
      return sa < sb ? -1 : 1;
    }
    ia++;
    ib++;
  }
  if (a.length !== b.length) {
    return a.length < b.length ? -1 : 1;
  }
  return a < b ? -1 : 1;
}

/** Folders-first + natural case-insensitive sort matching the daemon's `fs/list`. */
export function CompareFSEntriesClient(a: FSEntry, b: FSEntry): number {
  const ad = isEffectiveDirectory(a);
  const bd = isEffectiveDirectory(b);
  if (ad !== bd) return ad ? -1 : 1;
  return naturalCompareFold(a.name, b.name);
}
