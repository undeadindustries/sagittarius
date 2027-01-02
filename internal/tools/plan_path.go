package tools

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	// PlansSubdirName is the subdirectory name under <globalDir> or
	// <wsRoot>/<projectDir> that holds plan documents.
	PlansSubdirName = "plans"

	// PlansDirRelative is the legacy workspace-relative directory for plan files.
	// Kept exported for legacy read/present/edit compatibility and tests.
	PlansDirRelative = "docs/plans"

	// TeamSubdirName is the subdirectory under .sagittarius (and any custom
	// projectDir) used for Team Lead specs, charters, plans, and QA handoffs.
	TeamSubdirName = "team"

	// PlanTitleScanBytes caps how many leading bytes of a plan file are read
	// when scanning for its "# Title" Markdown heading.
	PlanTitleScanBytes = 16 * 1024

	// PlanFilePermGlobal is the restrictive file mode for plans stored under
	// the user's global home directory.
	PlanFilePermGlobal fs.FileMode = 0o600

	// PlanDirPermGlobal is the restrictive directory mode for global home plan
	// directories.
	PlanDirPermGlobal fs.FileMode = 0o700

	// PlanFilePermWorkspace is the file mode for fallback/legacy plans stored
	// inside a workspace directory.
	PlanFilePermWorkspace fs.FileMode = 0o644

	// PlanDirPermWorkspace is the directory mode for workspace fallback plan
	// directories.
	PlanDirPermWorkspace fs.FileMode = 0o755

	projectRootMarkerFile = ".project_root"
)

// PlanLocationKind classifies where a resolved plan lives.
type PlanLocationKind int

const (
	// PlanLocationActive indicates the workspace's active plans directory
	// (<globalDir>/plans/<slug>/ or active fallback <wsRoot>/<projectDir>/plans/).
	PlanLocationActive PlanLocationKind = iota
	// PlanLocationFallback indicates an in-workspace <projectDir>/plans/ file
	// referenced explicitly while global home plans are active.
	PlanLocationFallback
	// PlanLocationTeam indicates a handoff or plan file under <projectDir>/team/.
	PlanLocationTeam
	// PlanLocationLegacy indicates a legacy workspace docs/plans/ file.
	PlanLocationLegacy
)

// PlanResolveOptions controls which locations ResolvePlanTarget accepts.
type PlanResolveOptions struct {
	// AllowBareName resolves bare filenames (e.g. "phase-01.md") inside the
	// active plans directory.
	AllowBareName bool
	// AllowTeam also accepts <projectDir>/team/ and .sagittarius/team/.
	AllowTeam bool
	// AllowLegacyDocs also accepts legacy workspace docs/plans/.
	AllowLegacyDocs bool
	// AllowMigratedRemap remaps historical ~/.sagittarius/plans/<slug>/<rel>
	// or .sagittarius/plans/<rel> paths into the active plans dir when the
	// migrated file exists there.
	AllowMigratedRemap bool
	// ForWrite enforces write-time rules: creating new files under legacy
	// docs/plans/ is rejected with a message pointing to the active plans dir,
	// while editing an already-existing docs/plans/ file remains permitted.
	ForWrite bool
}

// ResolvedPlan describes a validated plan target along with the Host and file
// permissions required to read or write it safely.
type ResolvedPlan struct {
	AbsPath     string
	DisplayPath string
	Host        Host
	Kind        PlanLocationKind
	FilePerm    fs.FileMode
	DirPerm     fs.FileMode
}

// ReadFileCapped reads at most maxBytes of abs through host, preferring
// RangeReader.ReadFileRange(abs, 0, maxBytes+1) so remote SSH workspaces do not
// transfer multi-megabyte files across ToolHost just to preview or scan a
// header. When the file exceeds maxBytes, content is cut cleanly on a UTF-8
// rune boundary and truncated is true.
func ReadFileCapped(host Host, abs string, maxBytes int) (content string, truncated bool, err error) {
	if host == nil {
		host = LocalHost{}
	}
	if maxBytes <= 0 {
		return "", true, nil
	}
	var data []byte
	if rr, ok := host.(RangeReader); ok {
		data, err = rr.ReadFileRange(abs, 0, maxBytes+1)
	} else {
		data, err = host.ReadFile(abs)
	}
	if err != nil {
		return "", false, err
	}
	if len(data) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(data[cut]) {
			cut--
		}
		data = data[:cut]
		truncated = true
	}
	return string(data), truncated, nil
}

// ReadFileCapped reads at most maxBytes of abs through the workspace's Host,
// using RangeReader when supported and truncating on a UTF-8 rune boundary.
func (w *Workspace) ReadFileCapped(abs string, maxBytes int) (content string, truncated bool, err error) {
	if w == nil {
		return "", false, fmt.Errorf("bounded read requires a workspace")
	}
	return ReadFileCapped(w.Host(), abs, maxBytes)
}

// PlansDir returns the legacy absolute docs/plans directory under workspaceRoot.
func PlansDir(workspaceRoot string) string {
	return filepath.Join(workspaceRoot, PlansDirRelative)
}

// ResolvePlanPath resolves and validates that planPath stays within plansDir on
// the local filesystem. Prefer Workspace.ResolvePlanTarget when a Workspace is
// available so active global plans, fallback dirs, and remote ToolHost symlinks
// are honoured.
func ResolvePlanPath(planPath, projectRoot, plansDir string) (string, error) {
	abs, _, err := resolvePlanPathWithHost(LocalHost{}, planPath, projectRoot, plansDir, true)
	return abs, err
}

// ResolvePlanPath resolves and validates that planPath refers to a file inside
// the workspace's active plans directory, workspace fallback plans directory,
// or legacy docs/plans/ directory, allowing bare filenames.
func (w *Workspace) ResolvePlanPath(planPath string) (absPath, relPath string, err error) {
	rp, err := w.ResolvePlanTarget(planPath, PlanResolveOptions{
		AllowBareName:      true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	})
	if err != nil {
		return "", "", err
	}
	return rp.AbsPath, rp.DisplayPath, nil
}

// ResolvePlanOrTeamPath resolves and validates that pathStr refers to a plan
// file inside the active plans dir, fallback <projectDir>/plans/,
// <projectDir>/team/, or legacy docs/plans/.
func (w *Workspace) ResolvePlanOrTeamPath(pathStr string, allowBarePlanName bool) (absPath, relPath string, err error) {
	rp, err := w.ResolvePlanTarget(pathStr, PlanResolveOptions{
		AllowBareName:      allowBarePlanName,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	})
	if err != nil {
		return "", "", err
	}
	return rp.AbsPath, rp.DisplayPath, nil
}

// ResolvePlanTarget validates rawPath against the workspace's active plans
// directory (<globalDir>/plans/<slug>/ or fallback <wsRoot>/<projectDir>/plans/),
// optional fallback/team/legacy locations, and optional post-migration remaps,
// returning both the resolved path and the Host that owns it.
func (w *Workspace) ResolvePlanTarget(rawPath string, opts PlanResolveOptions) (ResolvedPlan, error) {
	if w == nil {
		return ResolvedPlan{}, fmt.Errorf("plan path resolution requires a workspace")
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ResolvedPlan{}, fmt.Errorf("plan file path must be non-empty")
	}
	if err := validatePathString(trimmed); err != nil {
		return ResolvedPlan{}, err
	}

	activeDir, activeDisplay, activeHost, activeFallback, activeSlug, projDir := w.plansSnapshot()
	activePosix := HostTargetOS(activeHost) != targetOSWindows

	// 1. Active plans directory (global home or active workspace fallback).
	if !activeFallback {
		if rp, ok, err := resolveGlobalPlanCandidate(trimmed, activeDir, activeDisplay, activeHost, activePosix, opts.AllowBareName); err != nil {
			return ResolvedPlan{}, err
		} else if ok {
			return rp, nil
		}
	} else {
		if abs, rel, ok, err := resolveWithinWorkspaceSubdir(activeHost, activePosix, trimmed, w.root, activeDir, opts.AllowBareName); err != nil {
			return ResolvedPlan{}, err
		} else if ok {
			return ResolvedPlan{
				AbsPath:     abs,
				DisplayPath: rel,
				Host:        activeHost,
				Kind:        PlanLocationActive,
				FilePerm:    PlanFilePermWorkspace,
				DirPerm:     PlanDirPermWorkspace,
			}, nil
		}
	}

	// 2. Workspace fallback plans directories (<projectDir>/plans/ and .sagittarius/plans/).
	for _, pDir := range protectedProjectDirs(projDir) {
		fbDir := joinForOS(w.posix, w.root, pDir, PlansSubdirName)
		abs, rel, ok, err := resolveWithinWorkspaceSubdir(w.Host(), w.posix, trimmed, w.root, fbDir, false)
		if err != nil {
			return ResolvedPlan{}, err
		}
		if ok {
			kind := PlanLocationFallback
			if activeFallback && pDir == projDir {
				kind = PlanLocationActive
			}
			return ResolvedPlan{
				AbsPath:     abs,
				DisplayPath: rel,
				Host:        w.Host(),
				Kind:        kind,
				FilePerm:    PlanFilePermWorkspace,
				DirPerm:     PlanDirPermWorkspace,
			}, nil
		}
	}

	// 3. Team directories (<projectDir>/team/ and .sagittarius/team/).
	if opts.AllowTeam {
		for _, pDir := range protectedProjectDirs(projDir) {
			teamDir := joinForOS(w.posix, w.root, pDir, TeamSubdirName)
			abs, rel, ok, err := resolveWithinWorkspaceSubdir(w.Host(), w.posix, trimmed, w.root, teamDir, false)
			if err != nil {
				return ResolvedPlan{}, err
			}
			if ok {
				return ResolvedPlan{
					AbsPath:     abs,
					DisplayPath: rel,
					Host:        w.Host(),
					Kind:        PlanLocationTeam,
					FilePerm:    PlanFilePermWorkspace,
					DirPerm:     PlanDirPermWorkspace,
				}, nil
			}
		}
	}

	// 4. Legacy docs/plans/ compatibility.
	if opts.AllowLegacyDocs {
		legacyDir := joinForOS(w.posix, w.root, PlansDirRelative)
		abs, rel, ok, err := resolveWithinWorkspaceSubdir(w.Host(), w.posix, trimmed, w.root, legacyDir, false)
		if err != nil {
			return ResolvedPlan{}, err
		}
		if ok {
			if opts.ForWrite {
				info, statErr := w.Host().Stat(abs)
				if statErr != nil || info.IsDir() {
					return ResolvedPlan{}, fmt.Errorf(
						"creating new plan files under legacy %s/ is disabled; write new plans under %s/",
						PlansDirRelative, activeDisplay,
					)
				}
			}
			return ResolvedPlan{
				AbsPath:     abs,
				DisplayPath: rel,
				Host:        w.Host(),
				Kind:        PlanLocationLegacy,
				FilePerm:    PlanFilePermWorkspace,
				DirPerm:     PlanDirPermWorkspace,
			}, nil
		}
	}

	// 5. Post-migration remap for historical plan cards after paths.globalDir or
	// paths.projectDir changed (only when the migrated file exists in activeDir).
	if opts.AllowMigratedRemap {
		if subpath, ok := extractMigratedPlanSubpath(trimmed, activeSlug); ok {
			if !activeFallback {
				cand := joinForOS(activePosix, activeDir, subpath)
				if rp, matched, err := resolveGlobalPlanCandidate(cand, activeDir, activeDisplay, activeHost, activePosix, false); err == nil && matched {
					if info, statErr := rp.Host.Stat(rp.AbsPath); statErr == nil && !info.IsDir() {
						return rp, nil
					}
				}
			} else {
				cand := joinForOS(activePosix, activeDir, subpath)
				if abs, rel, matched, err := resolveWithinWorkspaceSubdir(activeHost, activePosix, cand, w.root, activeDir, false); err == nil && matched {
					if info, statErr := activeHost.Stat(abs); statErr == nil && !info.IsDir() {
						return ResolvedPlan{
							AbsPath:     abs,
							DisplayPath: rel,
							Host:        activeHost,
							Kind:        PlanLocationActive,
							FilePerm:    PlanFilePermWorkspace,
							DirPerm:     PlanDirPermWorkspace,
						}, nil
					}
				}
			}
		}
	}

	if opts.AllowTeam {
		return ResolvedPlan{}, fmt.Errorf("path %q must be a file within %s/ or %s/%s/", trimmed, activeDisplay, projDir, TeamSubdirName)
	}
	return ResolvedPlan{}, fmt.Errorf("plan path %q must be a file within the plans directory (%s/)", trimmed, activeDisplay)
}

// ResolvePlanDirForRead reports whether dirPath targets the active global plans
// directory itself (or a subdirectory inside it) for read-only directory listing.
func (w *Workspace) ResolvePlanDirForRead(dirPath string) (absDir string, host Host, ok bool) {
	if w == nil {
		return "", nil, false
	}
	trimmed := strings.TrimSpace(dirPath)
	if trimmed == "" || validatePathString(trimmed) != nil {
		return "", nil, false
	}
	activeDir, _, activeHost, activeFallback, _, _ := w.plansSnapshot()
	if activeFallback {
		return "", nil, false
	}
	activePosix := HostTargetOS(activeHost) != targetOSWindows
	if !activePosix && validateWindowsPath(trimmed) != nil {
		return "", nil, false
	}
	cand, expanded := expandGlobalPlanInput(trimmed, activePosix)
	if !expanded {
		return "", nil, false
	}
	realPlans, err := resolveExistingPrefixForOS(activeHost, cleanForOS(activePosix, activeDir), activePosix)
	if err != nil {
		return "", nil, false
	}
	realCand, err := resolveExistingPrefixForOS(activeHost, cleanForOS(activePosix, cand), activePosix)
	if err != nil {
		return "", nil, false
	}
	if _, inside := relWithinForOS(activePosix, realPlans, realCand); !inside {
		return "", nil, false
	}
	return realCand, activeHost, true
}

// ResolveFileIO resolves a file path for read_file, write_file, edit, and diff
// previews. Tilde-prefixed paths ("~/..." or "~\...") are resolved strictly
// against the workspace's active global plans directory so they never create a
// literal "~" directory inside the workspace root. Other paths inside the
// workspace resolve via ResolvePath on ws.Host(); out-of-workspace absolute
// paths inside the active global plans directory resolve on PlansHost() with
// restrictive global permissions.
func (w *Workspace) ResolveFileIO(pathStr string, forWrite bool) (absPath string, host Host, filePerm, dirPerm fs.FileMode, isGlobalPlan bool, err error) {
	if w == nil {
		return "", nil, 0, 0, false, fmt.Errorf("file resolution requires a workspace")
	}
	trimmed := strings.TrimSpace(pathStr)
	if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		rp, planErr := w.ResolvePlanTarget(pathStr, PlanResolveOptions{
			AllowBareName:      false,
			AllowTeam:          false,
			AllowLegacyDocs:    false,
			AllowMigratedRemap: !forWrite,
			ForWrite:           forWrite,
		})
		if planErr == nil && rp.Kind == PlanLocationActive && !w.PlansUsingFallback() {
			return rp.AbsPath, rp.Host, rp.FilePerm, rp.DirPerm, true, nil
		}
		if !forWrite {
			if skillAbs, skillHost, ok := w.ResolveSkillReadPath(pathStr, false); ok {
				return skillAbs, skillHost, 0o400, 0o500, false, nil
			}
		}
		return "", nil, 0, 0, false, fmt.Errorf("path %q is outside the trusted workspace", pathStr)
	}
	abs, wsErr := w.ResolvePath(pathStr)
	if wsErr == nil {
		return abs, w.Host(), PlanFilePermWorkspace, PlanDirPermWorkspace, false, nil
	}
	rp, planErr := w.ResolvePlanTarget(pathStr, PlanResolveOptions{
		AllowBareName:      false,
		AllowTeam:          false,
		AllowLegacyDocs:    false,
		AllowMigratedRemap: !forWrite,
		ForWrite:           forWrite,
	})
	if planErr == nil && rp.Kind == PlanLocationActive && !w.PlansUsingFallback() {
		return rp.AbsPath, rp.Host, rp.FilePerm, rp.DirPerm, true, nil
	}
	if !forWrite {
		if skillAbs, skillHost, ok := w.ResolveSkillReadPath(pathStr, false); ok {
			return skillAbs, skillHost, 0o400, 0o500, false, nil
		}
	}
	return "", nil, 0, 0, false, wsErr
}

func resolveGlobalPlanCandidate(trimmed, activeDir, activeDisplay string, h Host, posix, allowBareName bool) (ResolvedPlan, bool, error) {
	if !posix {
		if err := validateWindowsPath(trimmed); err != nil {
			return ResolvedPlan{}, false, err
		}
	}

	var cand string
	if expanded, ok := expandGlobalPlanInput(trimmed, posix); ok {
		cand = expanded
	} else if allowBareName && !strings.ContainsAny(trimmed, `/\`) && trimmed != "." && trimmed != ".." {
		cand = joinForOS(posix, activeDir, trimmed)
	} else {
		return ResolvedPlan{}, false, nil
	}

	realPlans, err := resolveExistingPrefixForOS(h, cleanForOS(posix, activeDir), posix)
	if err != nil {
		return ResolvedPlan{}, false, fmt.Errorf("plans directory: %w", err)
	}
	realCand, err := resolveExistingPrefixForOS(h, cleanForOS(posix, cand), posix)
	if err != nil {
		return ResolvedPlan{}, false, fmt.Errorf("plan path: %w", err)
	}
	rel, inside := relWithinForOS(posix, realPlans, realCand)
	if !inside || rel == "." || rel == "" {
		return ResolvedPlan{}, false, nil
	}
	if isReservedPlanPath(rel) {
		return ResolvedPlan{}, false, fmt.Errorf("plan path %q cannot reference internal %s marker", trimmed, projectRootMarkerFile)
	}

	displayRoot := strings.TrimRight(activeDisplay, "/")
	if displayRoot == "" {
		displayRoot = config.FormatGlobalDirDisplay(realPlans)
	}
	return ResolvedPlan{
		AbsPath:     realCand,
		DisplayPath: displayRoot + "/" + rel,
		Host:        h,
		Kind:        PlanLocationActive,
		FilePerm:    PlanFilePermGlobal,
		DirPerm:     PlanDirPermGlobal,
	}, true, nil
}

// expandGlobalPlanInput expands a leading "~/" (or "~\") against ResolveHome()
// or accepts an already-absolute path. Relative non-tilde paths return ("", false).
func expandGlobalPlanInput(trimmed string, posix bool) (string, bool) {
	if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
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

func resolveWithinWorkspaceSubdir(h Host, posix bool, trimmed, projectRoot, subDir string, allowBareName bool) (absPath, relPath string, matched bool, err error) {
	if !posix {
		if err := validateWindowsPath(trimmed); err != nil {
			return "", "", false, err
		}
	}
	if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		return "", "", false, nil
	}

	realRoot, err := resolveExistingPrefixForOS(h, cleanForOS(posix, projectRoot), posix)
	if err != nil {
		return "", "", false, fmt.Errorf("workspace root: %w", err)
	}
	realSub, err := resolveExistingPrefixForOS(h, cleanForOS(posix, subDir), posix)
	if err != nil {
		return "", "", false, fmt.Errorf("plans directory: %w", err)
	}
	if _, insideRoot := relWithinForOS(posix, realRoot, realSub); !insideRoot {
		return "", "", false, nil
	}

	checkCandidate := func(candidate string) (string, string, bool, error) {
		realCand, resolveErr := resolveExistingPrefixForOS(h, cleanForOS(posix, candidate), posix)
		if resolveErr != nil {
			return "", "", false, fmt.Errorf("plan path: %w", resolveErr)
		}
		subRel, inSub := relWithinForOS(posix, realSub, realCand)
		if !inSub || subRel == "." || subRel == "" {
			return "", "", false, nil
		}
		rootRel, inRoot := relWithinForOS(posix, realRoot, realCand)
		if !inRoot || rootRel == "." || rootRel == "" {
			return "", "", false, nil
		}
		if isReservedPlanPath(subRel) {
			return "", "", false, fmt.Errorf("plan path %q cannot reference internal %s marker", trimmed, projectRootMarkerFile)
		}
		return realCand, rootRel, true, nil
	}

	if isAbsForOS(posix, trimmed) {
		return checkCandidate(trimmed)
	}

	// Build candidate relative to realRoot using target-OS path semantics.
	relInput := trimmed
	if posix {
		relInput = strings.ReplaceAll(relInput, `\`, "/")
	}
	fromRoot := cleanForOS(posix, joinForOS(posix, realRoot, relInput))
	if subRel, ok := relWithinForOS(posix, realSub, fromRoot); ok && subRel != "." && subRel != "" {
		return checkCandidate(fromRoot)
	}

	if allowBareName && !strings.ContainsAny(trimmed, `/\`) && trimmed != "." && trimmed != ".." {
		return checkCandidate(joinForOS(posix, realSub, trimmed))
	}

	return "", "", false, nil
}

func resolvePlanPathWithHost(h Host, planPath, projectRoot, plansDir string, allowBareName bool) (absPath, relPath string, err error) {
	trimmed := strings.TrimSpace(planPath)
	if trimmed == "" {
		return "", "", fmt.Errorf("plan file path must be non-empty")
	}
	if err := validatePathString(trimmed); err != nil {
		return "", "", err
	}
	posix := HostTargetOS(h) != targetOSWindows
	abs, rel, ok, err := resolveWithinWorkspaceSubdir(h, posix, trimmed, projectRoot, plansDir, allowBareName)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", fmt.Errorf("plan path %q must be a file within the plans directory (%s)", trimmed, PlansDirRelative)
	}
	return abs, rel, nil
}

// extractMigratedPlanSubpath extracts a safe relative subpath under a project's
// plans folder from an older display or absolute path recorded before a
// paths.globalDir or paths.projectDir migration (for example
// "~/.sagittarius/plans/<slug>/phase-1.md" or ".sagittarius/plans/phase-1.md").
func extractMigratedPlanSubpath(trimmed, slug string) (string, bool) {
	slash := strings.ReplaceAll(trimmed, `\`, "/")
	if slug != "" {
		marker := "/" + PlansSubdirName + "/" + slug + "/"
		if idx := strings.LastIndex(slash, marker); idx >= 0 {
			rest := slash[idx+len(marker):]
			if clean, ok := sanitizeMigratedSubpath(rest); ok {
				return clean, true
			}
		}
	}
	const legacyFallbackPrefix = SagittariusDirName + "/" + PlansSubdirName + "/"
	if strings.HasPrefix(slash, legacyFallbackPrefix) {
		rest := strings.TrimPrefix(slash, legacyFallbackPrefix)
		if clean, ok := sanitizeMigratedSubpath(rest); ok {
			return clean, true
		}
	}
	return "", false
}

func sanitizeMigratedSubpath(rel string) (string, bool) {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.HasPrefix(rel, "/") {
		return "", false
	}
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", false
	}
	if isReservedPlanPath(clean) {
		return "", false
	}
	return clean, true
}

func isReservedPlanPath(slashRel string) bool {
	base := path.Base(strings.ReplaceAll(slashRel, `\`, "/"))
	return strings.EqualFold(base, projectRootMarkerFile)
}

func cleanForOS(posix bool, p string) string {
	if posix {
		return path.Clean(p)
	}
	return filepath.Clean(p)
}

func isAbsForOS(posix bool, p string) bool {
	if posix {
		return path.IsAbs(p)
	}
	return filepath.IsAbs(p)
}

func relWithinForOS(posix bool, root, p string) (string, bool) {
	if posix {
		return posixRelWithin(root, p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// validatePlanWritePath verifies that write_file / edit target a file inside
// the active plans dir, fallback <projectDir>/plans/, <projectDir>/team/, or
// an already-existing legacy docs/plans/ file. Bare filenames are rejected here
// because write_file resolves relative paths against the workspace root.
func validatePlanWritePath(pathStr string, ws *Workspace) error {
	_, err := ws.ResolvePlanTarget(pathStr, PlanResolveOptions{
		AllowBareName:   false,
		AllowTeam:       true,
		AllowLegacyDocs: true,
		ForWrite:        true,
	})
	return err
}

// validatePlanPresentPath verifies that present_plan targets a file inside
// the active plans dir, fallback <projectDir>/plans/, <projectDir>/team/, or
// legacy docs/plans/, allowing bare filenames that present_plan itself resolves
// inside the active plans directory.
func validatePlanPresentPath(pathStr string, ws *Workspace) error {
	_, err := ws.ResolvePlanTarget(pathStr, PlanResolveOptions{
		AllowBareName:      true,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	})
	return err
}

func isSubpath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}
