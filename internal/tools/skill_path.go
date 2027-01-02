package tools

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const skillManifestFileName = "SKILL.md"

// ResolveSkillReadPath validates that rawPath points strictly inside a
// configured read-only SkillReadRoot (such as ~/.sagittarius/skills/<name>/...
// or a remote host's synced skills cache). It never grants write access and
// enforces two-stage containment so symlinked skill directories work safely
// while intra-skill symlinks escaping out of a skill directory are blocked.
func (w *Workspace) ResolveSkillReadPath(rawPath string, allowDir bool) (absPath string, host Host, ok bool) {
	if w == nil {
		return "", nil, false
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || validatePathString(trimmed) != nil || hasDotDotSegment(trimmed) {
		return "", nil, false
	}
	roots := w.SkillReadRoots()
	if len(roots) == 0 {
		return "", nil, false
	}

	for _, root := range roots {
		h := root.Host
		if h == nil {
			h = LocalHost{}
		}
		posix := HostTargetOS(h) != targetOSWindows
		if !posix && validateWindowsPath(trimmed) != nil {
			continue
		}

		cand, okCand := expandSkillReadInput(trimmed, h, posix)
		if !okCand {
			continue
		}

		if root.RequireSkillFile {
			if abs, matched := resolveUserSkillReadTarget(h, posix, root.Dir, cand, allowDir); matched {
				return abs, h, true
			}
			continue
		}

		if abs, matched := resolveCachedSkillReadTarget(h, posix, root.Dir, cand, allowDir); matched {
			return abs, h, true
		}
	}
	return "", nil, false
}

// ResolveSkillListDirPath allows list_directory to inspect either a skill
// subdirectory (via ResolveSkillReadPath) or the top-level SkillReadRoot
// directory itself (such as <globalDir>/skills or ~/.agents/skills). It is
// intentionally separate from ResolveSkillReadPath so read_file and
// grep_search remain strictly scoped to validated skill subdirectories while
// parent directories like <globalDir> itself stay blocked.
func (w *Workspace) ResolveSkillListDirPath(rawPath string) (absPath string, host Host, ok bool) {
	if abs, h, matched := w.ResolveSkillReadPath(rawPath, true); matched {
		return abs, h, true
	}
	if w == nil {
		return "", nil, false
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || validatePathString(trimmed) != nil || hasDotDotSegment(trimmed) {
		return "", nil, false
	}
	for _, root := range w.SkillReadRoots() {
		h := root.Host
		if h == nil {
			h = LocalHost{}
		}
		posix := HostTargetOS(h) != targetOSWindows
		if !posix && validateWindowsPath(trimmed) != nil {
			continue
		}
		cand, okCand := expandSkillReadInput(trimmed, h, posix)
		if !okCand {
			continue
		}
		cleanRoot := cleanForOS(posix, root.Dir)
		realRoot, err := resolveExistingPrefixForOS(h, cleanRoot, posix)
		if err != nil {
			continue
		}
		if samePathForOS(posix, cand, cleanRoot) || samePathForOS(posix, cand, realRoot) {
			info, statErr := h.Stat(realRoot)
			if statErr == nil && info.IsDir() {
				return realRoot, h, true
			}
		}
	}
	return "", nil, false
}

func samePathForOS(posix bool, a, b string) bool {
	ca := cleanForOS(posix, a)
	cb := cleanForOS(posix, b)
	if posix {
		return ca == cb
	}
	return strings.EqualFold(ca, cb)
}

func expandSkillReadInput(trimmed string, h Host, posix bool) (string, bool) {
	if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		if _, isLocal := h.(LocalHost); !isLocal {
			return "", false
		}
		home, err := config.ResolveHome()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", false
		}
		rest := trimmed[2:]
		if posix {
			rest = strings.ReplaceAll(rest, `\`, "/")
			return path.Clean(path.Join(home, rest)), true
		}
		return filepath.Clean(filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(rest, `\`, "/")))), true
	}
	if isAbsForOS(posix, trimmed) {
		return cleanForOS(posix, trimmed), true
	}
	return "", false
}

// resolveUserSkillReadTarget verifies two-stage containment for user skill
// roots (<globalDir>/skills or ~/.agents/skills):
//  1. cand must logically lie under <root>/<skillDir>[/<subpath>].
//  2. <root>/<skillDir> is canonicalized via EvalSymlinks (permitting symlinked
//     skill folders) and must contain a regular SKILL.md manifest.
//  3. cand itself is canonicalized and must stay strictly within that skill's
//     canonical directory (blocking symlinks that escape into credentials/etc.).
func resolveUserSkillReadTarget(h Host, posix bool, rootDir, cand string, allowDir bool) (string, bool) {
	cleanRoot := cleanForOS(posix, rootDir)
	realRoot, err := resolveExistingPrefixForOS(h, cleanRoot, posix)
	if err != nil {
		return "", false
	}

	// Match cand against either the logical root or its symlink-resolved form
	// (for example /var/... vs /private/var/... on macOS).
	matchedRoot := ""
	relFromRoot := ""
	if rel, ok := relWithinForOS(posix, cleanRoot, cand); ok && rel != "." && rel != "" {
		matchedRoot = cleanRoot
		relFromRoot = rel
	} else if rel, ok := relWithinForOS(posix, realRoot, cand); ok && rel != "." && rel != "" {
		matchedRoot = realRoot
		relFromRoot = rel
	} else {
		return "", false
	}

	skillSeg, subRel, hasSub := strings.Cut(relFromRoot, "/")
	if skillSeg == "" || skillSeg == "." || skillSeg == ".." {
		return "", false
	}
	if !hasSub && !allowDir {
		return "", false
	}

	skillLogical := joinForOS(posix, matchedRoot, skillSeg)
	realSkillDir, err := resolveExistingPrefixForOS(h, skillLogical, posix)
	if err != nil {
		return "", false
	}
	manifestInfo, err := h.Stat(joinForOS(posix, realSkillDir, skillManifestFileName))
	if err != nil || manifestInfo.IsDir() {
		return "", false
	}

	targetLogical := skillLogical
	if hasSub {
		if isReservedPlanPath(subRel) {
			return "", false
		}
		targetLogical = joinForOS(posix, skillLogical, subRel)
	}
	realTarget, err := resolveExistingPrefixForOS(h, cleanForOS(posix, targetLogical), posix)
	if err != nil {
		return "", false
	}
	relWithinSkill, inside := relWithinForOS(posix, realSkillDir, realTarget)
	if !inside {
		return "", false
	}
	if !allowDir && (relWithinSkill == "." || relWithinSkill == "") {
		return "", false
	}
	return realTarget, true
}

func resolveCachedSkillReadTarget(h Host, posix bool, rootDir, cand string, allowDir bool) (string, bool) {
	realRoot, err := resolveExistingPrefixForOS(h, cleanForOS(posix, rootDir), posix)
	if err != nil {
		return "", false
	}
	realCand, err := resolveExistingPrefixForOS(h, cleanForOS(posix, cand), posix)
	if err != nil {
		return "", false
	}
	rel, inside := relWithinForOS(posix, realRoot, realCand)
	if !inside || rel == "." || rel == "" {
		return "", false
	}
	if !allowDir && !strings.Contains(rel, "/") {
		return "", false
	}
	if isReservedPlanPath(rel) {
		return "", false
	}
	return realCand, true
}

func hasDotDotSegment(raw string) bool {
	normalized := strings.ReplaceAll(raw, `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
