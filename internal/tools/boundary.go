package tools

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Snapshotter records file mutations so the user can review them (/diff,
// Changes tab) and revert them (/undo, reject). The scheduler calls
// CaptureWrite immediately before a file-mutating tool executes and CommitWrite
// immediately after it succeeds. A nil Snapshotter disables snapshotting.
type Snapshotter interface {
	CaptureWrite(absPath string)
	CommitWrite(absPath, toolName, callID string)
}

// IsProtectedWritePath reports whether absPath is Sagittarius-managed metadata
// the agent and editor must never write to directly, regardless of boundary
// enforcement: <root>/.sagittarius/snapshots and <root>/.sagittarius/trash.
func IsProtectedWritePath(root, absPath string) bool {
	return IsProtectedWritePathFor(root, absPath, SagittariusDirName)
}

// IsProtectedWritePathFor reports whether absPath is Sagittarius-managed
// metadata the agent and editor must never write to directly. It always
// protects both <root>/<projectDir>/{snapshots,trash} and
// <root>/.sagittarius/{snapshots,trash} for defense-in-depth.
func IsProtectedWritePathFor(root, absPath, projectDir string) bool {
	target := GuardPathKey(absPath)
	dirs := protectedProjectDirs(projectDir)
	for _, dir := range dirs {
		for _, sub := range []string{"snapshots", "trash"} {
			protected := GuardPathKey(filepath.Join(root, dir, sub))
			if target == protected || isSubpath(protected, target) {
				return true
			}
		}
	}
	return false
}

// IsProtectedEditPath reports whether absPath under root is a protected
// Sagittarius or Git control path (.sagittarius/snapshots, .sagittarius/trash,
// .git/config, .git/hooks/**) or matches any caller-configured extraGlobs.
// Shared across the local tool Scheduler, remote toolhost, and workspace
// fsservice so local and remote writes enforce identical protection.
func IsProtectedEditPath(root, absPath string, extraGlobs []string) bool {
	return IsProtectedEditPathFor(root, absPath, SagittariusDirName, extraGlobs)
}

// IsProtectedEditPathFor reports whether absPath under root is a protected
// Sagittarius metadata path (for either projectDir or ".sagittarius"), a Git
// control path (.git/config, .git/hooks/**), or matches any caller-configured
// extraGlobs.
func IsProtectedEditPathFor(root, absPath, projectDir string, extraGlobs []string) bool {
	if IsProtectedWritePathFor(root, absPath, projectDir) {
		return true
	}
	foldedRoot := GuardPathKey(root)
	foldedTarget := GuardPathKey(absPath)
	rel, err := filepath.Rel(foldedRoot, foldedTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	slashRel := filepath.ToSlash(rel)
	if slashRel == ".git/config" || slashRel == ".git/hooks" || strings.HasPrefix(slashRel, ".git/hooks/") {
		return true
	}
	for _, g := range extraGlobs {
		g = strings.ToLower(strings.TrimSpace(g))
		if g == "" {
			continue
		}
		if matched, _ := path.Match(g, slashRel); matched {
			return true
		}
	}
	return false
}

// protectedProjectDirs returns the project metadata directory names whose
// snapshots/ and trash/ subdirectories must be guarded. It always includes
// SagittariusDirName and appends a validated single-segment projectDir when
// different.
func protectedProjectDirs(projectDir string) []string {
	dir := normalizeProjectDirName(projectDir)
	if strings.EqualFold(dir, SagittariusDirName) {
		return []string{SagittariusDirName}
	}
	return []string{SagittariusDirName, dir}
}

func normalizeProjectDirName(projectDir string) string {
	dir := strings.TrimSpace(projectDir)
	if dir == "" || dir == "." || dir == ".." || strings.ContainsAny(dir, `/\:`) {
		return SagittariusDirName
	}
	return dir
}

// protectedSearchExcludeArgs returns ripgrep `-g` negative globs excluding
// internal trash/ and snapshots/ directories for both projectDir and the
// default ".sagittarius" directory.
func protectedSearchExcludeArgs(projectDir string) []string {
	dirs := protectedProjectDirs(projectDir)
	args := make([]string, 0, len(dirs)*4)
	for _, dir := range dirs {
		args = append(args,
			"-g", "!"+dir+"/trash/**",
			"-g", "!"+dir+"/snapshots/**",
		)
	}
	return args
}

// GuardPathKey folds a path into the spelling a protected-path guard must
// compare, so filesystem aliasing cannot dodge an exact string match:
//
//   - case is folded, because NTFS and default APFS are case-insensitive and
//     `.SAGITTARIUS\Snapshots` opens the same directory;
//   - trailing dots and spaces are stripped from each component, because
//     Win32 path normalisation drops them (`.git.\hooks` is `.git\hooks`);
//   - anything from the first ':' in a component is dropped, because NTFS
//     treats `name:stream` as an alternate data stream of `name`.
//
// The result is only for comparison, never for opening files. Folding on
// case-sensitive filesystems as well makes a guard slightly broader there,
// which is the safe direction.
func GuardPathKey(p string) string {
	p = filepath.Clean(p)
	vol := filepath.VolumeName(p)
	parts := strings.Split(p[len(vol):], string(filepath.Separator))
	for i, part := range parts {
		if part == "." || part == ".." {
			continue
		}
		if idx := strings.IndexByte(part, ':'); idx >= 0 {
			part = part[:idx]
		}
		if trimmed := strings.TrimRight(part, ". "); trimmed != "" {
			part = trimmed
		}
		parts[i] = strings.ToLower(part)
	}
	return strings.ToLower(vol) + strings.Join(parts, string(filepath.Separator))
}

// SagittariusDirName is the per-project Sagittarius directory name.
const SagittariusDirName = ".sagittarius"

// ProjectBoundaryAllow reports whether a tool call is permitted under the
// project-boundary policy. The protected-path guard for write_file is always
// applied; the out-of-root checks (file writes and the shell heuristic) apply
// only when enforce is true. ws may be nil (no workspace → allow).
func ProjectBoundaryAllow(enforce bool, toolName string, args map[string]any, ws *Workspace) (bool, string) {
	if ws == nil {
		return true, ""
	}
	name := canonicalToolName(toolName)

	if IsFileMutatingTool(name) {
		projectDir := ws.ProjectDirName()
		if p, err := stringArg(args, ParamFilePath); err == nil {
			abs := resolveCandidate(p, ws.Root())
			if IsProtectedEditPathFor(ws.Root(), abs, projectDir, nil) {
				return false, "project boundary: writing to protected Sagittarius or Git metadata is not allowed"
			}
			if resolved, rErr := ws.ResolvePath(p); rErr == nil && IsProtectedEditPathFor(ws.Root(), resolved, projectDir, nil) {
				return false, "project boundary: writing to protected Sagittarius or Git metadata is not allowed"
			}
			if _, isLocal := ws.Host().(LocalHost); isLocal {
				if target, tErr := resolveAtomicWriteTarget(abs); tErr == nil && IsProtectedEditPathFor(ws.Root(), target, projectDir, nil) {
					return false, "project boundary: writing to protected Sagittarius or Git metadata is not allowed"
				}
			}
		}
	}

	if !enforce {
		return true, ""
	}

	switch name {
	case WriteFileToolName, EditToolName:
		p, err := stringArg(args, ParamFilePath)
		if err != nil {
			return true, "" // let the tool surface its own argument error
		}
		if resolvesOutsideRoot(p, ws.Root()) {
			if rp, planErr := ws.ResolvePlanTarget(p, PlanResolveOptions{ForWrite: true}); planErr == nil && rp.Kind == PlanLocationActive {
				return true, ""
			}
			return false, fmt.Sprintf(
				"project boundary: writing outside the project root is blocked (%s)", p)
		}
		return true, ""
	case ShellToolName:
		cmd := optionalStringArg(args, ShellParamCommand)
		if outside, target := ShellMutatesOutsideRoot(cmd, ws.Root()); outside {
			return false, fmt.Sprintf(
				"project boundary: shell command appears to modify a path outside the project root (%s); "+
					"disable security.projectBoundary.enforce to allow", target)
		}
		return true, ""
	default:
		return true, ""
	}
}

// resolveCandidate builds the absolute path a target string refers to, relative
// to root for non-absolute inputs.
func resolveCandidate(target, root string) string {
	t := strings.Trim(strings.TrimSpace(target), "\"'")
	if t == "" {
		return root
	}
	if filepath.IsAbs(t) {
		return filepath.Clean(t)
	}
	return filepath.Clean(filepath.Join(root, t))
}

// resolvesOutsideRoot reports whether target points outside root. A leading "~"
// (home expansion) is treated as outside since it escapes the project.
func resolvesOutsideRoot(target, root string) bool {
	t := strings.Trim(strings.TrimSpace(target), "\"'")
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, "~") {
		return true
	}
	abs := resolveCandidate(t, root)
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return true
	}
	return rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
