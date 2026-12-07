const WINDOWS_RESERVED = new Set([
  "con",
  "prn",
  "aux",
  "nul",
  "com1",
  "com2",
  "com3",
  "com4",
  "com5",
  "com6",
  "com7",
  "com8",
  "com9",
  "lpt1",
  "lpt2",
  "lpt3",
  "lpt4",
  "lpt5",
  "lpt6",
  "lpt7",
  "lpt8",
  "lpt9",
]);

/** Joins a workspace-relative parent directory (`""` for root) and child path. */
export function joinRelPath(parentDirRel: string, child: string): string {
  const cleanParent = parentDirRel.replace(/^\/+|\/+$/g, "");
  const cleanChild = child.replace(/^\/+|\/+$/g, "");
  if (!cleanParent) return cleanChild;
  if (!cleanChild) return cleanParent;
  return `${cleanParent}/${cleanChild}`;
}

/** Returns the workspace-relative parent directory (`""` for root children). */
export function parentDirRel(relPath: string): string {
  const clean = relPath.replace(/^\/+|\/+$/g, "");
  const idx = clean.lastIndexOf("/");
  return idx > 0 ? clean.slice(0, idx) : "";
}

/**
 * Splits a filename into `{ stem, ext }` so inline Rename selects only `stem`
 * (keeping leading-dot files like `.gitignore` intact with `ext: ""`).
 */
export function splitBaseAndExt(fileName: string): { stem: string; ext: string } {
  const dot = fileName.lastIndexOf(".");
  if (dot <= 0 || dot === fileName.length - 1) {
    return { stem: fileName, ext: "" };
  }
  return {
    stem: fileName.slice(0, dot),
    ext: fileName.slice(dot),
  };
}

/**
 * Computes Finder-style duplicate names: `foo copy.ts`, `foo copy 2.ts`, etc.
 */
export function nextDuplicateName(
  origName: string,
  existingNames: ReadonlySet<string>,
): string {
  const { stem, ext } = splitBaseAndExt(origName);
  // Strip an existing ` copy` or ` copy N` suffix so duplicating a copy increments cleanly.
  const copyMatch = /^(.*?) copy(?: (\d+))?$/.exec(stem);
  const rootStem = copyMatch?.[1] ? copyMatch[1] : stem;

  const first = `${rootStem} copy${ext}`;
  if (!existingNames.has(first)) {
    return first;
  }
  let n = 2;
  while (existingNames.has(`${rootStem} copy ${n}${ext}`)) {
    n++;
  }
  return `${rootStem} copy ${n}${ext}`;
}

/** Picks `origName` if unused in destination folder, else a `copy` variant. */
export function nextPasteCopyName(
  origName: string,
  existingNames: ReadonlySet<string>,
): string {
  if (!existingNames.has(origName)) return origName;
  return nextDuplicateName(origName, existingNames);
}

/**
 * Validates a user-entered file/folder name (or relative sub-path when
 * `allowSlashes` is true for New File / New Folder). Returns an error message
 * or `null` when valid.
 */
export function validateEntryName(
  rawInput: string,
  opts: {
    allowSlashes: boolean;
    isWindowsHost: boolean;
    existingSiblings?: ReadonlySet<string> | undefined;
    currentName?: string | undefined;
  },
): string | null {
  const trimmed = rawInput.trim();
  if (!trimmed) {
    return "Name cannot be empty.";
  }
  for (let i = 0; i < trimmed.length; i++) {
    const code = trimmed.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return "Name cannot contain control characters.";
    }
  }
  if (trimmed.startsWith("/") || trimmed.startsWith("\\") || trimmed.startsWith("~")) {
    return "Path must be relative to the selected folder.";
  }
  if (!opts.allowSlashes && (trimmed.includes("/") || trimmed.includes("\\"))) {
    return "Name cannot contain path separators.";
  }
  if (opts.allowSlashes && trimmed.includes("\\")) {
    return "Use forward slashes (/) for nested paths.";
  }

  const segments = opts.allowSlashes ? trimmed.split("/") : [trimmed];
  for (const seg of segments) {
    if (!seg || seg === "." || seg === "..") {
      return "Invalid path segment.";
    }
    if (seg.toLowerCase() === ".git") {
      return "'.git' is reserved by Git.";
    }
    if (opts.isWindowsHost) {
      if (/[<>:"|?*]/.test(seg)) {
        return `Invalid character in "${seg}".`;
      }
      if (seg.endsWith(".") || seg.endsWith(" ")) {
        return "Windows names cannot end with a dot or space.";
      }
      const dot = seg.indexOf(".");
      const stem = (dot >= 0 ? seg.slice(0, dot) : seg).toLowerCase();
      if (WINDOWS_RESERVED.has(stem)) {
        return `"${seg}" is a reserved Windows device name.`;
      }
    }
  }

  const firstSeg = segments[0] ?? trimmed;
  if (
    opts.existingSiblings &&
    segments.length === 1 &&
    firstSeg !== opts.currentName &&
    opts.existingSiblings.has(firstSeg)
  ) {
    return `"${firstSeg}" already exists in this folder.`;
  }
  return null;
}

/** Formats up to `maxShown` paths for destructive confirmation dialogs. */
export function formatConfirmPathList(paths: readonly string[], maxShown = 10): string {
  const shown = paths.slice(0, maxShown).map((p) => `• ${p}`);
  const extra = paths.length - shown.length;
  if (extra > 0) {
    shown.push(`…and ${extra} more`);
  }
  return shown.join("\n");
}
