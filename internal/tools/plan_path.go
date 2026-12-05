package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PlansDirRelative is the workspace-relative directory for plan files.
const PlansDirRelative = "docs/plans"

// PlansDir returns the absolute plans directory under the workspace root.
func PlansDir(workspaceRoot string) string {
	return filepath.Join(workspaceRoot, PlansDirRelative)
}

// ResolvePlanPath resolves and validates that planPath stays within plansDir on
// the local filesystem. Prefer Workspace.ResolvePlanPath when a Workspace is
// available so remote ToolHost symlinks and OS path rules are honoured.
func ResolvePlanPath(planPath, projectRoot, plansDir string) (string, error) {
	abs, _, err := resolvePlanPathWithHost(LocalHost{}, planPath, projectRoot, plansDir, true)
	return abs, err
}

// ResolvePlanPath resolves and validates that planPath refers to a file strictly
// inside the workspace's docs/plans/ directory, resolving symlinks through the
// workspace's Host so remote SSH workspaces enforce the same containment boundary.
// It accepts absolute paths under docs/plans/, workspace-relative paths under
// docs/plans/, or a bare filename (resolved inside docs/plans/). It returns both
// the resolved host path and the canonical repo-relative slash path (e.g.
// "docs/plans/my-plan.md").
func (w *Workspace) ResolvePlanPath(planPath string) (absPath, relPath string, err error) {
	if w == nil {
		return "", "", fmt.Errorf("plan path resolution requires a workspace")
	}
	return resolvePlanPathWithHost(w.Host(), planPath, w.root, PlansDir(w.root), true)
}

func resolvePlanPathWithHost(h Host, planPath, projectRoot, plansDir string, allowBareName bool) (absPath, relPath string, err error) {
	trimmed := strings.TrimSpace(planPath)
	if trimmed == "" {
		return "", "", fmt.Errorf("plan file path must be non-empty")
	}
	if err := validatePathString(trimmed); err != nil {
		return "", "", err
	}
	if hostTargetOS(h) == targetOSWindows {
		if err := validateWindowsPath(trimmed); err != nil {
			return "", "", err
		}
	}

	realRoot, err := resolveExistingPrefix(h, filepath.Clean(projectRoot))
	if err != nil {
		return "", "", fmt.Errorf("workspace root: %w", err)
	}
	realPlans, err := resolveExistingPrefix(h, filepath.Clean(plansDir))
	if err != nil {
		return "", "", fmt.Errorf("plans directory: %w", err)
	}
	if !isSubpath(realRoot, realPlans) {
		return "", "", fmt.Errorf("plans directory %q resolves outside the workspace", plansDir)
	}

	checkCandidate := func(candidate string) (string, string, error) {
		realCand, resolveErr := resolveExistingPrefix(h, filepath.Clean(candidate))
		if resolveErr != nil {
			return "", "", fmt.Errorf("plan path: %w", resolveErr)
		}
		if realCand == realPlans || !isSubpath(realPlans, realCand) || !isSubpath(realRoot, realCand) {
			return "", "", fmt.Errorf("plan path %q must be a file within the plans directory (%s)", trimmed, PlansDirRelative)
		}
		rel, relErr := filepath.Rel(realRoot, realCand)
		if relErr != nil {
			return "", "", fmt.Errorf("plan relative path: %w", relErr)
		}
		return realCand, filepath.ToSlash(rel), nil
	}

	if filepath.IsAbs(trimmed) {
		return checkCandidate(trimmed)
	}

	fromRoot := filepath.Clean(filepath.Join(realRoot, trimmed))
	if isSubpath(realPlans, fromRoot) {
		return checkCandidate(fromRoot)
	}

	// Bare filenames without directory separators (for example "phase-01.md")
	// resolve inside docs/plans/ when permitted by the caller.
	slashTrimmed := strings.ReplaceAll(trimmed, "\\", "/")
	if allowBareName && !strings.Contains(slashTrimmed, "/") && slashTrimmed != "." && slashTrimmed != ".." {
		return checkCandidate(filepath.Join(realPlans, trimmed))
	}

	return "", "", fmt.Errorf("plan path %q must be a file within the plans directory (%s)", trimmed, PlansDirRelative)
}

// validatePlanWritePath verifies that write_file / edit target a file inside
// docs/plans/. Unlike ResolvePlanPath, bare filenames are rejected here because
// write_file resolves relative paths against the workspace root, not docs/plans/.
func validatePlanWritePath(pathStr string, ws *Workspace) error {
	if ws == nil {
		return fmt.Errorf("plan write requires a workspace")
	}
	_, _, err := resolvePlanPathWithHost(ws.Host(), pathStr, ws.root, PlansDir(ws.root), false)
	return err
}

// validatePlanPresentPath verifies that present_plan targets a file inside
// docs/plans/, allowing bare filenames that present_plan itself resolves under
// docs/plans/.
func validatePlanPresentPath(pathStr string, ws *Workspace) error {
	if ws == nil {
		return fmt.Errorf("plan path resolution requires a workspace")
	}
	_, _, err := ws.ResolvePlanPath(pathStr)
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
