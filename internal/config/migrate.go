package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// LegacyLocalMigrationResult mirrors fork migrateLegacyLocalSettings.ts output.
type LegacyLocalMigrationResult struct {
	Migrated     bool
	MigratedKeys []struct{ From, To string }
	DroppedKeys  []string
	Settings     *Settings
}

// MigrateLegacyLocalSettings rewrites local.* into providers.local-vllm.* when
// present. Idempotent stub — full parity with fork Phase 2.2 migration.
func MigrateLegacyLocalSettings(s *Settings) LegacyLocalMigrationResult {
	result := LegacyLocalMigrationResult{Settings: s}
	if s == nil {
		return result
	}
	localRaw, ok := s.Raw["local"]
	if !ok || len(localRaw) == 0 {
		return result
	}
	var local map[string]json.RawMessage
	if err := json.Unmarshal(localRaw, &local); err != nil {
		return result
	}
	nonEmpty := legacyNonEmptyKeys(local)
	if len(nonEmpty) == 0 {
		return result
	}

	mappings := []struct{ legacy, provider string }{
		{"url", "baseUrl"},
		{"model", "model"},
		{"contextLimit", "contextLimit"},
		{"timeout", "timeout"},
		{"enableTools", "enableTools"},
		{"promptMode", "promptMode"},
		{"compressionThreshold", "compressionThreshold"},
		{"preserveFraction", "preserveFraction"},
		{"temperature", "temperature"},
	}

	if s.Providers == nil {
		s.Providers = &ProvidersSettings{}
	}
	if s.Providers.Extra == nil {
		s.Providers.Extra = make(map[string]json.RawMessage)
	}

	localVllmRaw := s.Providers.Extra["local-vllm"]
	var localVllm map[string]json.RawMessage
	if len(localVllmRaw) > 0 {
		_ = json.Unmarshal(localVllmRaw, &localVllm)
	}
	if localVllm == nil {
		localVllm = make(map[string]json.RawMessage)
	}

	for _, legacyKey := range nonEmpty {
		mapped := false
		for _, m := range mappings {
			if m.legacy != legacyKey {
				continue
			}
			mapped = true
			if _, exists := localVllm[m.provider]; !exists {
				localVllm[m.provider] = local[legacyKey]
			}
			result.MigratedKeys = append(result.MigratedKeys, struct{ From, To string }{legacyKey, m.provider})
			break
		}
		if !mapped {
			result.DroppedKeys = append(result.DroppedKeys, legacyKey)
		}
	}

	b, _ := json.Marshal(localVllm)
	s.Providers.Extra["local-vllm"] = b

	if s.Providers.Active == "" {
		s.Providers.Active = "local-vllm"
	}

	delete(s.Raw, "local")
	result.Migrated = true
	result.Settings = s
	return result
}

// legacyBuiltinPresetIDs are the provider ids that were native built-ins before
// the preset-template collapse (AD-072). On load they are re-materialized as
// ordinary providers.custom.<id> definitions (reusing the same id) whenever a
// user's settings still reference them, so stored credentials and the documented
// env var (e.g. OPENAI_API_KEY) keep resolving and the provider appears in the
// /providers list as an editable custom row.
var legacyBuiltinPresetIDs = []string{string(BuiltInOpenAI), string(BuiltInOpenAIResponses)}

// MigrateLegacyBuiltins converts references to the former openai/openai-responses
// built-ins into providers.custom.<id> definitions synthesized from their preset
// templates. It is idempotent: an id that already has a custom definition, or is
// not referenced (neither active nor carrying a typed instance block), is left
// untouched. It returns true when it changed settings.
func MigrateLegacyBuiltins(s *Settings) bool {
	if s == nil || s.Providers == nil {
		return false
	}
	changed := false
	for _, id := range legacyBuiltinPresetIDs {
		if !legacyBuiltinReferenced(s, id) {
			continue
		}
		if s.Providers.Custom != nil {
			if _, ok := s.Providers.Custom[id]; ok {
				continue // already materialized
			}
		}
		preset, ok := LookupProviderPreset(id)
		if !ok {
			continue
		}
		if s.Providers.Custom == nil {
			s.Providers.Custom = make(map[string]CustomProviderDefinition)
		}
		s.Providers.Custom[id] = preset.ToCustomProviderDefinition()
		changed = true
	}
	return changed
}

// legacyBuiltinReferenced reports whether settings still point at a former
// built-in id (as the active provider or via its typed instance-override block).
func legacyBuiltinReferenced(s *Settings, id string) bool {
	if s.Providers.Active == id {
		return true
	}
	switch id {
	case string(BuiltInOpenAI):
		return s.Providers.OpenAI != nil
	case string(BuiltInOpenAIResponses):
		return s.Providers.OpenAIResponses != nil
	}
	return false
}

const (
	legacyAnthropicBaseURL = "https://api.anthropic.com/v1/chat/completions"
	nativeAnthropicBaseURL = "https://api.anthropic.com/v1/messages"
)

// MigrateAnthropicPreset upgrades an uncustomized providers.custom.anthropic
// entry from the old OpenAI-compatible preset to the native Anthropic Messages
// endpoint. User-edited URLs or wire formats are left untouched.
func MigrateAnthropicPreset(s *Settings) bool {
	if s == nil || s.Providers == nil || s.Providers.Custom == nil {
		return false
	}
	def, ok := s.Providers.Custom["anthropic"]
	if !ok {
		return false
	}
	wf := def.WireFormat
	if wf != "" && wf != WireFormatOpenAIChat {
		return false
	}
	if strings.TrimRight(strings.TrimSpace(def.BaseURL), "/") != legacyAnthropicBaseURL {
		return false
	}
	def.WireFormat = WireFormatAnthropic
	def.BaseURL = nativeAnthropicBaseURL
	if def.DefaultModel == "" {
		def.DefaultModel = "claude-opus-5-5"
	}
	if def.DefaultContextLimit == nil || *def.DefaultContextLimit == 200_000 {
		limit := 1_000_000
		def.DefaultContextLimit = &limit
	}
	s.Providers.Custom["anthropic"] = def
	return true
}

func legacyNonEmptyKeys(local map[string]json.RawMessage) []string {
	var keys []string
	for k, v := range local {
		if len(v) == 0 {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) == nil && s == "" {
			continue
		}
		if string(v) == "null" {
			continue
		}
		keys = append(keys, k)
	}
	return keys
}

// ─── Directory migration engine ──────────────────────────────────────────────

// ErrMigrationConflict is returned when a target directory already contains
// files or mismatched entry types that collide with entries being migrated.
// Migration fails closed before moving a single file.
var ErrMigrationConflict = errors.New("directory migration conflict")

// GlobalMigrationResult summarizes a MigrateGlobalDir operation.
type GlobalMigrationResult struct {
	OldDir  string
	NewDir  string
	Moved   []string
	Changed bool
}

// ProjectMigrationResult summarizes a MigrateProjectDir operation.
type ProjectMigrationResult struct {
	OldDir  string
	NewDir  string
	Moved   []string
	Changed bool
}

// ProjectDirFS extends ProjectFS with directory listing and stat primitives
// needed to migrate a workspace's project directory over local or remote hosts.
// tools.Host satisfies this interface natively without an adapter.
type ProjectDirFS interface {
	ProjectFS
	ReadDir(path string) ([]fs.DirEntry, error)
	Stat(path string) (fs.FileInfo, error)
}

const (
	globalRunDirName       = "run"
	projectTempPrefix      = ".sag-tmp-"
	copyBufferByteSize     = 32 * 1024
	maxPointerPayloadBytes = 48 * 1024
)

// canonicalGlobalEntries is the allowlist of Sagittarius-owned top-level
// entries inside a global directory. Used when migrating out of a shared
// custom directory (for example ~/.agent) so files belonging to other tools
// are never touched.
var canonicalGlobalEntries = []string{
	"settings.json",
	"projects.json",
	"AGENTS.md",
	"MEMORY.md",
	"skills",
	"agents",
	"prompts",
	"extensions",
	"tmp",
	"history",
	"plans",
	"logs",
	"ssh",
	"client-tls",
	"daemon",
	"desktop-ui.json",
	"composer-drafts",
	"desktop-backups",
	"hot-exit",
	"tui-drafts",
	"sagittarius-credentials.json",
	"credentials.enc",
	"trusted_hooks.json",
	"bin",
	"cache",
	"googlechat-state.json",
}

// unambiguousGlobalEntries lists Sagittarius-specific runtime files and
// subtrees that are never shared with other agent tools. When leaving a custom
// directory whose home.json lacks a preexisting-entry snapshot (for example a
// manually authored home.json), only ManagedEntries plus these unambiguous
// paths are eligible to move; shared ecosystem names (skills, agents, prompts,
// extensions, bin, AGENTS.md, MEMORY.md) stay untouched unless recorded.
var unambiguousGlobalEntries = []string{
	"settings.json",
	"projects.json",
	"sagittarius-credentials.json",
	"credentials.enc",
	"trusted_hooks.json",
	"desktop-ui.json",
	"desktop-backups",
	"composer-drafts",
	"hot-exit",
	"tui-drafts",
	"daemon/tls",
	"client-tls",
	"history",
	"tmp",
	"logs",
	"cache",
	"ssh",
	"googlechat-state.json",
}

// canonicalGlobalDirSet marks top-level directory entries in
// canonicalGlobalEntries whose immediate children are recorded in
// PreexistingEntries when migrating into an already-populated directory.
var canonicalGlobalDirSet = map[string]bool{
	"skills":          true,
	"agents":          true,
	"prompts":         true,
	"extensions":      true,
	"tmp":             true,
	"history":         true,
	"plans":           true,
	"logs":            true,
	"ssh":             true,
	"client-tls":      true,
	"daemon":          true,
	"composer-drafts": true,
	"desktop-backups": true,
	"hot-exit":        true,
	"tui-drafts":      true,
	"bin":             true,
	"cache":           true,
}

type homePointerRecord struct {
	Version            int      `json:"version"`
	GlobalDir          string   `json:"globalDir"`
	ManagedEntries     []string `json:"managedEntries,omitempty"`
	PreexistingEntries []string `json:"preexistingEntries"`
	hasPreexisting     bool
}

// canonicalProjectEntries is the allowlist of Sagittarius-owned entries inside
// a per-project directory when migrating out of a custom folder name.
var canonicalProjectEntries = []string{
	"settings.json",
	"MEMORY.md",
	"skills",
	"agents",
	"plans",
	"team",
	"trash",
	"snapshots",
	"worktrees",
}

// MigrateGlobalDir safely migrates global Sagittarius files from the active
// global directory to targetRaw (or back to the canonical ~/.sagittarius when
// targetRaw is empty), commits or removes ~/.sagittarius/home.json, and rolls
// back all moves on any mid-flight error.
func MigrateGlobalDir(targetRaw string) (GlobalMigrationResult, error) {
	return migrateGlobalDirWithMover(targetRaw, defaultOSMover())
}

type osMover struct {
	renameFn func(oldPath, newPath string) error
}

func defaultOSMover() osMover {
	return osMover{renameFn: os.Rename}
}

type moveOp struct {
	rel    string // slash-separated path relative to oldDir/newDir
	src    string
	dst    string
	isDir  bool
	dedupe bool
}

type completedOSMove struct {
	src    string
	dst    string
	copied bool
}

func migrateGlobalDirWithMover(targetRaw string, mover osMover) (GlobalMigrationResult, error) {
	if envOverride := strings.TrimSpace(os.Getenv(GlobalDirEnvOverride)); envOverride != "" {
		return GlobalMigrationResult{}, fmt.Errorf(
			"migrate global dir: cannot migrate %s while $%s (%q) overrides the global directory in the environment; unset %s first",
			GlobalDirSettingKey, GlobalDirEnvOverride, envOverride, GlobalDirEnvOverride,
		)
	}
	canonicalDir, err := CanonicalSagittariusDir()
	if err != nil {
		return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: %w", err)
	}
	oldDir, err := ResolveSagittariusDir()
	if err != nil {
		return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: resolve current dir: %w", err)
	}

	var newDir string
	if strings.TrimSpace(targetRaw) == "" {
		newDir = canonicalDir
	} else {
		newDir, err = ValidateGlobalDirOverride(targetRaw)
		if err != nil {
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: %w", err)
		}
	}

	if sameDirPath(oldDir, newDir) {
		return GlobalMigrationResult{OldDir: oldDir, NewDir: newDir, Changed: false}, nil
	}

	oldResolved, _ := resolveExistingAncestor(oldDir)
	newResolved, _ := resolveExistingAncestor(newDir)
	if isSubpath(oldResolved, newResolved) || isSubpath(newResolved, oldResolved) {
		return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: cannot migrate between nested directories %q and %q", oldDir, newDir)
	}

	ptrPath := filepath.Join(canonicalDir, HomePointerFileName)
	var prevPtr *homePointerRecord
	if !sameDirPath(oldDir, canonicalDir) {
		if rec, ok := readHomePointerRecord(ptrPath); ok {
			prevPtr = rec
		}
	}
	prevPreexistingSet := buildSanitizedRelSet(nil)
	if prevPtr != nil {
		prevPreexistingSet = buildSanitizedRelSet(prevPtr.PreexistingEntries)
	}

	oldInfo, statErr := os.Stat(oldDir)
	oldExists := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: stat %q: %w", oldDir, statErr)
	}
	if oldExists && !oldInfo.IsDir() {
		return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: current global path %q is not a directory", oldDir)
	}

	var ops []moveOp
	var dedupeOps []moveOp
	var mergedSrcDirs []string
	if oldExists {
		candidates, candErr := collectGlobalCandidates(oldDir, canonicalDir, prevPtr)
		if candErr != nil {
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: list entries: %w", candErr)
		}
		var conflicts []string
		if planErr := planOSMoves(oldDir, newDir, candidates, &ops, &dedupeOps, &mergedSrcDirs, &conflicts); planErr != nil {
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: pre-flight check: %w", planErr)
		}
		if len(conflicts) > 0 {
			sort.Strings(conflicts)
			return GlobalMigrationResult{OldDir: oldDir, NewDir: newDir}, fmt.Errorf("%w: %s", ErrMigrationConflict, strings.Join(conflicts, ", "))
		}
	}

	var nextPreexisting []string
	if !sameDirPath(newDir, canonicalDir) {
		var preErr error
		nextPreexisting, preErr = scanPreexistingGlobalEntries(newDir, mergedSrcDirs, oldDir)
		if preErr != nil {
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: inspect target %q: %w", newDir, preErr)
		}
	}

	var createdDirs []string
	var completed []completedOSMove
	rollback := func() {
		for i := len(completed) - 1; i >= 0; i-- {
			m := completed[i]
			if m.copied {
				// Rollback best-effort: original src was preserved for EXDEV copies.
				_ = os.RemoveAll(m.dst)
				continue
			}
			_ = mover.renameFn(m.dst, m.src)
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			_ = os.Remove(createdDirs[i])
		}
	}

	if err := mkdirAllTracked(newDir, 0o700, &createdDirs); err != nil {
		rollback()
		return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: create target %q: %w", newDir, err)
	}

	moved := make([]string, 0, len(ops)+len(dedupeOps))
	managed := make([]string, 0, len(ops))
	var cleanupSrcParents []string
	for _, op := range ops {
		if err := mkdirAllTracked(filepath.Dir(op.dst), 0o700, &createdDirs); err != nil {
			rollback()
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: prepare parent for %q: %w", op.rel, err)
		}
		copied, err := moveOSEntry(mover, op.src, op.dst)
		if err != nil {
			rollback()
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: move %q: %w", op.rel, err)
		}
		completed = append(completed, completedOSMove{src: op.src, dst: op.dst, copied: copied})
		moved = append(moved, op.rel)
		managed = append(managed, op.rel)
		for dirRel := path.Dir(op.rel); dirRel != "." && dirRel != ""; dirRel = path.Dir(dirRel) {
			if _, pre := prevPreexistingSet[dirRel]; !pre {
				cleanupSrcParents = append(cleanupSrcParents, filepath.Join(oldDir, filepath.FromSlash(dirRel)))
			}
		}
	}
	for _, op := range dedupeOps {
		moved = append(moved, op.rel)
	}
	sort.Strings(moved)
	sort.Strings(managed)
	managed = slices.Compact(managed)

	// Commit bootstrap pointer atomically. Any error rolls back every move.
	if sameDirPath(newDir, canonicalDir) {
		if err := os.Remove(ptrPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			rollback()
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: remove %s: %w", HomePointerFileName, err)
		}
	} else {
		rec := homePointerRecord{
			Version:            HomePointerVersion,
			GlobalDir:          newDir,
			ManagedEntries:     managed,
			PreexistingEntries: nextPreexisting,
		}
		if err := writeHomePointerRecordAtomic(canonicalDir, rec); err != nil {
			rollback()
			return GlobalMigrationResult{}, fmt.Errorf("migrate global dir: write %s: %w", HomePointerFileName, err)
		}
	}

	// Post-commit cleanup: remove EXDEV-copied sources, deduped sources, and
	// any now-empty source directories that did not pre-exist before migration.
	for _, m := range completed {
		if m.copied {
			_ = os.RemoveAll(m.src)
		}
	}
	for _, op := range dedupeOps {
		_ = os.Remove(op.src)
	}
	nonPreexistingMerged := make([]string, 0, len(mergedSrcDirs))
	for _, d := range mergedSrcDirs {
		if rel, rErr := filepath.Rel(oldDir, d); rErr == nil {
			if _, pre := prevPreexistingSet[filepath.ToSlash(rel)]; pre {
				continue
			}
		}
		nonPreexistingMerged = append(nonPreexistingMerged, d)
	}
	removeEmptyDirsBottomUp(append(nonPreexistingMerged, cleanupSrcParents...), os.Remove)
	if !sameDirPath(oldDir, canonicalDir) && len(prevPreexistingSet) == 0 {
		_ = os.Remove(oldDir)
	}

	return GlobalMigrationResult{
		OldDir:  oldDir,
		NewDir:  newDir,
		Moved:   moved,
		Changed: true,
	}, nil
}

func collectGlobalCandidates(oldDir, canonicalDir string, prevPtr *homePointerRecord) ([]string, error) {
	if sameDirPath(oldDir, canonicalDir) {
		entries, err := os.ReadDir(oldDir)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			name := e.Name()
			if name == HomePointerFileName || name == globalRunDirName {
				continue
			}
			out = append(out, name)
		}
		sort.Strings(out)
		return out, nil
	}

	// Custom directory (potentially shared with other tools): collect recorded
	// ManagedEntries plus Sagittarius entries created after migration, while
	// never moving files or directories that pre-existed in oldDir before
	// Sagittarius migrated into it.
	var prevManaged []string
	hasPreexistingSnapshot := false
	preexistingSet := map[string]struct{}{}
	if prevPtr != nil {
		prevManaged = prevPtr.ManagedEntries
		hasPreexistingSnapshot = prevPtr.hasPreexisting
		preexistingSet = buildSanitizedRelSet(prevPtr.PreexistingEntries)
	}

	cleanManaged := make([]string, 0, len(prevManaged))
	partialTopDirs := make(map[string]bool)
	exactTopDirs := make(map[string]bool)
	expandableDirs := make(map[string]bool)
	for _, raw := range prevManaged {
		rel, ok := sanitizeManagedRelPath(raw)
		if !ok {
			continue
		}
		if _, pre := preexistingSet[rel]; pre {
			continue
		}
		cleanManaged = append(cleanManaged, rel)
		if top, _, hasSub := strings.Cut(rel, "/"); hasSub {
			partialTopDirs[top] = true
			for dir := path.Dir(rel); dir != "." && dir != ""; dir = path.Dir(dir) {
				expandableDirs[dir] = true
			}
		} else {
			exactTopDirs[rel] = true
		}
	}
	for rel := range preexistingSet {
		if canonicalGlobalDirSet[rel] {
			expandableDirs[rel] = true
		}
		for dir := path.Dir(rel); dir != "." && dir != ""; dir = path.Dir(dir) {
			expandableDirs[dir] = true
		}
	}

	seen := make(map[string]struct{}, len(cleanManaged)+len(canonicalGlobalEntries))
	var rawList []string
	addIfExists := func(rel string) {
		if _, dup := seen[rel]; dup {
			return
		}
		if _, err := os.Lstat(filepath.Join(oldDir, filepath.FromSlash(rel))); err != nil {
			return
		}
		seen[rel] = struct{}{}
		rawList = append(rawList, rel)
	}

	for _, rel := range cleanManaged {
		addIfExists(rel)
	}

	var collectRel func(rel string)
	collectRel = func(rel string) {
		top, _, _ := strings.Cut(rel, "/")
		if top == HomePointerFileName || top == globalRunDirName {
			return
		}
		full := filepath.Join(oldDir, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			return
		}
		if _, pre := preexistingSet[rel]; !pre {
			if !hasPreexistingSnapshot && !strings.Contains(rel, "/") && partialTopDirs[rel] && !exactTopDirs[rel] {
				return
			}
			addIfExists(rel)
			return
		}
		// Entry pre-existed in oldDir. Only inspect inside known shared
		// container directories whose pre-existing children were snapshotted;
		// pre-existing files and opaque sibling folders (e.g. skills/other)
		// remain completely untouched.
		if !info.IsDir() || !expandableDirs[rel] {
			return
		}
		entries, readErr := os.ReadDir(full)
		if readErr != nil {
			return
		}
		for _, e := range entries {
			collectRel(path.Join(rel, e.Name()))
		}
	}

	entryAllowlist := unambiguousGlobalEntries
	if hasPreexistingSnapshot {
		entryAllowlist = canonicalGlobalEntries
	}
	for _, rel := range entryAllowlist {
		collectRel(rel)
	}

	return pruneNestedRelPaths(rawList), nil
}

func buildSanitizedRelSet(raws []string) map[string]struct{} {
	out := make(map[string]struct{}, len(raws))
	for _, raw := range raws {
		if rel, ok := sanitizeManagedRelPath(raw); ok {
			out[rel] = struct{}{}
		}
	}
	return out
}

func scanPreexistingGlobalEntries(targetDir string, mergedSrcDirs []string, oldDir string) ([]string, error) {
	info, err := os.Lstat(targetDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return []string{}, nil
	}

	topEntries, err := os.ReadDir(targetDir)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(topEntries)*2)
	var topOnly []string
	var full []string
	add := func(rel string, isTop bool) {
		clean, ok := sanitizeManagedRelPath(rel)
		if !ok {
			return
		}
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		full = append(full, clean)
		if isTop {
			topOnly = append(topOnly, clean)
		}
	}

	for _, e := range topEntries {
		name := e.Name()
		if name == HomePointerFileName || name == globalRunDirName {
			continue
		}
		add(name, true)
		if !canonicalGlobalDirSet[name] {
			continue
		}
		subPath := filepath.Join(targetDir, name)
		subInfo, subErr := os.Lstat(subPath)
		if subErr != nil || !subInfo.IsDir() {
			continue
		}
		children, readErr := os.ReadDir(subPath)
		if readErr != nil {
			continue
		}
		for _, c := range children {
			childRel := name + "/" + c.Name()
			add(childRel, false)
			if name == "daemon" && c.Name() == "tls" {
				tlsPath := filepath.Join(subPath, "tls")
				if tInfo, tErr := os.Lstat(tlsPath); tErr == nil && tInfo.IsDir() {
					if tlsChildren, tcErr := os.ReadDir(tlsPath); tcErr == nil {
						for _, tc := range tlsChildren {
							add("daemon/tls/"+tc.Name(), false)
						}
					}
				}
			}
		}
	}

	for _, srcDir := range mergedSrcDirs {
		relDir, relErr := filepath.Rel(oldDir, srcDir)
		if relErr != nil {
			continue
		}
		slashDir := filepath.ToSlash(relDir)
		add(slashDir, false)
		dstMerged := filepath.Join(targetDir, relDir)
		if mInfo, mErr := os.Lstat(dstMerged); mErr == nil && mInfo.IsDir() {
			if children, cErr := os.ReadDir(dstMerged); cErr == nil {
				for _, c := range children {
					add(path.Join(slashDir, c.Name()), false)
				}
			}
		}
	}

	sort.Strings(full)
	sort.Strings(topOnly)
	if encoded, mErr := json.Marshal(full); mErr == nil && len(encoded) <= maxPointerPayloadBytes {
		return full, nil
	}
	return topOnly, nil
}

func readHomePointerRecord(pointerPath string) (*homePointerRecord, bool) {
	raw, ok := readBoundedRegularFile(pointerPath, maxHomePointerBytes)
	if !ok {
		return nil, false
	}
	var rec homePointerRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err == nil {
		if rawPre, exists := fields["preexistingEntries"]; exists && string(bytes.TrimSpace(rawPre)) != "null" {
			rec.hasPreexisting = true
		}
	}
	return &rec, true
}

func sanitizeManagedRelPath(raw string) (string, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if s == "" || strings.HasPrefix(s, "/") {
		return "", false
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	top, _, _ := strings.Cut(cleaned, "/")
	if top == HomePointerFileName || top == globalRunDirName {
		return "", false
	}
	return cleaned, true
}

func pruneNestedRelPaths(rels []string) []string {
	sort.Strings(rels)
	out := make([]string, 0, len(rels))
	for _, rel := range rels {
		covered := false
		for _, prev := range out {
			if rel == prev || strings.HasPrefix(rel, prev+"/") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, rel)
		}
	}
	return out
}

func planOSMoves(oldDir, newDir string, candidates []string, ops, dedupeOps *[]moveOp, mergedSrcDirs, conflicts *[]string) error {
	for _, rel := range candidates {
		if err := planOSMoveOne(oldDir, newDir, rel, ops, dedupeOps, mergedSrcDirs, conflicts); err != nil {
			return err
		}
	}
	return nil
}

func planOSMoveOne(oldDir, newDir, rel string, ops, dedupeOps *[]moveOp, mergedSrcDirs, conflicts *[]string) error {
	src := filepath.Join(oldDir, filepath.FromSlash(rel))
	dst := filepath.Join(newDir, filepath.FromSlash(rel))

	srcInfo, err := os.Lstat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat source %q: %w", rel, err)
	}
	srcMode := srcInfo.Mode()
	if isSkippedSpecialMode(srcMode) {
		return nil
	}
	if !srcMode.IsDir() && !srcMode.IsRegular() && srcMode&os.ModeSymlink == 0 {
		return fmt.Errorf("unsupported non-regular file %q (%s)", rel, srcMode)
	}

	dstInfo, err := os.Lstat(dst)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			*ops = append(*ops, moveOp{
				rel:   rel,
				src:   src,
				dst:   dst,
				isDir: srcInfo.IsDir(),
			})
			return nil
		}
		return fmt.Errorf("stat destination %q: %w", rel, err)
	}

	// Destination already exists: merge directories recursively, dedupe
	// byte-identical files/symlinks, and fail closed on any real conflict.
	dstMode := dstInfo.Mode()
	if srcMode.IsDir() && dstMode.IsDir() {
		*mergedSrcDirs = append(*mergedSrcDirs, src)
		entries, readErr := os.ReadDir(src)
		if readErr != nil {
			return fmt.Errorf("read source dir %q: %w", rel, readErr)
		}
		for _, entry := range entries {
			childRel := path.Join(rel, entry.Name())
			if err := planOSMoveOne(oldDir, newDir, childRel, ops, dedupeOps, mergedSrcDirs, conflicts); err != nil {
				return err
			}
		}
		return nil
	}
	if srcMode.IsRegular() && dstMode.IsRegular() {
		equal, cmpErr := osFilesEqual(src, dst)
		if cmpErr != nil {
			return fmt.Errorf("compare %q: %w", rel, cmpErr)
		}
		if equal {
			*dedupeOps = append(*dedupeOps, moveOp{
				rel:    rel,
				src:    src,
				dst:    dst,
				dedupe: true,
			})
			return nil
		}
		*conflicts = append(*conflicts, rel)
		return nil
	}
	if srcMode&os.ModeSymlink != 0 && dstMode&os.ModeSymlink != 0 {
		srcTarget, errS := os.Readlink(src)
		dstTarget, errD := os.Readlink(dst)
		if errS == nil && errD == nil && srcTarget == dstTarget {
			*dedupeOps = append(*dedupeOps, moveOp{
				rel:    rel,
				src:    src,
				dst:    dst,
				dedupe: true,
			})
			return nil
		}
	}
	*conflicts = append(*conflicts, rel)
	return nil
}

func osFilesEqual(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if ai.Size() != bi.Size() {
		return false, nil
	}
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer func() { _ = fa.Close() }()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer func() { _ = fb.Close() }()

	bufA := make([]byte, copyBufferByteSize)
	bufB := make([]byte, copyBufferByteSize)
	for {
		nA, errA := io.ReadFull(fa, bufA)
		nB, errB := io.ReadFull(fb, bufB)
		if nA != nB || !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		eofA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		eofB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if errA != nil && !eofA {
			return false, errA
		}
		if errB != nil && !eofB {
			return false, errB
		}
		if eofA && eofB {
			return true, nil
		}
		if eofA != eofB {
			return false, nil
		}
	}
}

func moveOSEntry(mover osMover, src, dst string) (copied bool, err error) {
	err = mover.renameFn(src, dst)
	if err == nil {
		return false, nil
	}
	if !isCrossDeviceErr(err) {
		return false, err
	}
	if copyErr := copyOSTreeSynced(src, dst); copyErr != nil {
		_ = os.RemoveAll(dst)
		return false, fmt.Errorf("cross-device copy: %w", copyErr)
	}
	return true, nil
}

func isCrossDeviceErr(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}

func copyOSTreeSynced(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	mode := info.Mode()
	if mode&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if mode.IsDir() {
		perm := mode.Perm()
		if perm == 0 {
			perm = 0o700
		}
		if err := os.MkdirAll(dst, perm); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyOSTreeSynced(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if isSkippedSpecialMode(mode) {
		return nil
	}
	if !mode.IsRegular() {
		return fmt.Errorf("cannot copy non-regular file %q (%s)", src, mode)
	}
	return copyOSFileSynced(src, dst, mode.Perm())
}

func isSkippedSpecialMode(mode fs.FileMode) bool {
	return mode&(fs.ModeSocket|fs.ModeNamedPipe) != 0
}

func copyOSFileSynced(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	parent := filepath.Dir(dst)
	tmp, err := os.CreateTemp(parent, ".sag-migrate-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		cleanup()
		return err
	}
	if perm == 0 {
		perm = 0o600
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func writeHomePointerAtomic(canonicalDir string, ptr HomePointer) error {
	return writeHomePointerValueAtomic(canonicalDir, ptr)
}

func writeHomePointerRecordAtomic(canonicalDir string, rec homePointerRecord) error {
	if rec.PreexistingEntries == nil {
		rec.PreexistingEntries = []string{}
	}
	return writeHomePointerValueAtomic(canonicalDir, rec)
}

func writeHomePointerValueAtomic(canonicalDir string, payload any) error {
	if err := os.MkdirAll(canonicalDir, 0o700); err != nil {
		return fmt.Errorf("create canonical dir %q: %w", canonicalDir, err)
	}
	out, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("encode home pointer: %w", err)
	}
	out = append(out, '\n')

	tmp, err := os.CreateTemp(canonicalDir, ".home-*.json.tmp")
	if err != nil {
		return fmt.Errorf("create temp home pointer: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(out); err != nil {
		cleanup()
		return fmt.Errorf("write temp home pointer: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp home pointer: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp home pointer: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp home pointer: %w", err)
	}
	ptrPath := filepath.Join(canonicalDir, HomePointerFileName)
	if err := os.Rename(tmpPath, ptrPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit home pointer: %w", err)
	}
	return nil
}

func mkdirAllTracked(dir string, perm fs.FileMode, created *[]string) error {
	clean := filepath.Clean(dir)
	var missing []string
	cur := clean
	for {
		if _, err := os.Stat(cur); err == nil {
			break
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], perm); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		*created = append(*created, missing[i])
	}
	return nil
}

func isSubpath(parent, child string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func removeEmptyDirsBottomUp(dirs []string, removeFn func(string) error) {
	if len(dirs) == 0 {
		return
	}
	ordered := slices.Clone(dirs)
	sort.Slice(ordered, func(i, j int) bool {
		return len(ordered[i]) > len(ordered[j])
	})
	for _, d := range ordered {
		_ = removeFn(d)
	}
}

// MigrateProjectDir safely migrates a project's Sagittarius directory from
// <workDir>/<oldDirName> to <workDir>/<newDirName> with pre-flight conflict
// checking and rollback on failure. It supports both local OS workspaces
// (pfs == nil) and remote workspaces implementing ProjectDirFS.
func MigrateProjectDir(workDir, oldDirName, newDirName string, pfs ProjectFS) (ProjectMigrationResult, error) {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: %w", ErrNoProjectScope)
	}
	oldName, err := normalizeProjectDirArg(oldDirName)
	if err != nil {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: invalid old dir: %w", err)
	}
	newName, err := normalizeProjectDirArg(newDirName)
	if err != nil {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: invalid new dir: %w", err)
	}

	if pfs == nil {
		return migrateProjectDirLocal(workDir, oldName, newName, defaultOSMover())
	}
	dirFS, ok := pfs.(ProjectDirFS)
	if !ok {
		return ProjectMigrationResult{}, errors.New("migrate project dir: filesystem does not implement ProjectDirFS")
	}
	return migrateProjectDirRemote(workDir, oldName, newName, dirFS)
}

func normalizeProjectDirArg(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return SagittariusDir, nil
	}
	return ValidateProjectDirName(raw)
}

func migrateProjectDirLocal(workDir, oldName, newName string, mover osMover) (ProjectMigrationResult, error) {
	oldPath := ProjectSagittariusDirFor(workDir, oldName)
	newPath := ProjectSagittariusDirFor(workDir, newName)
	if oldName == newName {
		return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath, Changed: false}, nil
	}

	oldInfo, err := os.Stat(oldPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath, Changed: false}, nil
		}
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: stat %q: %w", oldPath, err)
	}
	if !oldInfo.IsDir() {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: %q is not a directory", oldPath)
	}

	candidates, err := collectProjectCandidates(oldName, func() ([]fs.DirEntry, error) {
		return os.ReadDir(oldPath)
	}, func(name string) bool {
		_, statErr := os.Lstat(filepath.Join(oldPath, name))
		return statErr == nil
	})
	if err != nil {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: list %q: %w", oldPath, err)
	}

	var ops []moveOp
	var dedupeOps []moveOp
	var mergedSrcDirs []string
	var conflicts []string
	if err := planOSMoves(oldPath, newPath, candidates, &ops, &dedupeOps, &mergedSrcDirs, &conflicts); err != nil {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: pre-flight check: %w", err)
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath}, fmt.Errorf("%w: %s", ErrMigrationConflict, strings.Join(conflicts, ", "))
	}

	if len(ops) == 0 && len(dedupeOps) == 0 && len(mergedSrcDirs) == 0 {
		// Nothing inside oldPath matched (e.g. empty .sagittarius dir); remove
		// oldPath if empty so no empty .sagittarius folder remains.
		removed := os.Remove(oldPath) == nil
		return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath, Changed: removed}, nil
	}

	var createdDirs []string
	var completed []completedOSMove
	rollback := func() {
		for i := len(completed) - 1; i >= 0; i-- {
			m := completed[i]
			if m.copied {
				_ = os.RemoveAll(m.dst)
				continue
			}
			_ = mover.renameFn(m.dst, m.src)
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			_ = os.Remove(createdDirs[i])
		}
	}

	if len(ops) > 0 {
		if err := mkdirAllTracked(newPath, 0o700, &createdDirs); err != nil {
			rollback()
			return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: create target %q: %w", newPath, err)
		}
	}

	moved := make([]string, 0, len(ops)+len(dedupeOps))
	for _, op := range ops {
		if err := mkdirAllTracked(filepath.Dir(op.dst), 0o700, &createdDirs); err != nil {
			rollback()
			return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: prepare parent for %q: %w", op.rel, err)
		}
		copied, moveErr := moveOSEntry(mover, op.src, op.dst)
		if moveErr != nil {
			rollback()
			return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: move %q: %w", op.rel, moveErr)
		}
		completed = append(completed, completedOSMove{src: op.src, dst: op.dst, copied: copied})
		moved = append(moved, op.rel)
	}
	for _, op := range dedupeOps {
		moved = append(moved, op.rel)
	}
	sort.Strings(moved)

	for _, m := range completed {
		if m.copied {
			_ = os.RemoveAll(m.src)
		}
	}
	for _, op := range dedupeOps {
		_ = os.Remove(op.src)
	}
	removeEmptyDirsBottomUp(mergedSrcDirs, os.Remove)
	_ = os.Remove(oldPath)

	return ProjectMigrationResult{
		OldDir:  oldPath,
		NewDir:  newPath,
		Moved:   moved,
		Changed: true,
	}, nil
}

func migrateProjectDirRemote(workDir, oldName, newName string, dirFS ProjectDirFS) (ProjectMigrationResult, error) {
	join := projectJoinFunc(workDir)
	dirOf := projectDirFunc(workDir)
	oldPath := join(workDir, oldName)
	newPath := join(workDir, newName)
	if oldName == newName {
		return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath, Changed: false}, nil
	}

	oldInfo, err := dirFS.Stat(oldPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath, Changed: false}, nil
		}
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: stat %q: %w", oldPath, err)
	}
	if !oldInfo.IsDir() {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: %q is not a directory", oldPath)
	}

	candidates, err := collectProjectCandidates(oldName, func() ([]fs.DirEntry, error) {
		return dirFS.ReadDir(oldPath)
	}, func(name string) bool {
		_, statErr := dirFS.Stat(join(oldPath, name))
		return statErr == nil
	})
	if err != nil {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: list %q: %w", oldPath, err)
	}

	var ops []moveOp
	var dedupeOps []moveOp
	var mergedSrcDirs []string
	var conflicts []string
	if err := planFSMoves(dirFS, join, oldPath, newPath, candidates, &ops, &dedupeOps, &mergedSrcDirs, &conflicts); err != nil {
		return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: pre-flight check: %w", err)
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath}, fmt.Errorf("%w: %s", ErrMigrationConflict, strings.Join(conflicts, ", "))
	}

	if len(ops) == 0 && len(dedupeOps) == 0 && len(mergedSrcDirs) == 0 {
		removed := dirFS.Remove(oldPath) == nil
		return ProjectMigrationResult{OldDir: oldPath, NewDir: newPath, Changed: removed}, nil
	}

	var createdDirs []string
	var completed []moveOp
	rollback := func() {
		for i := len(completed) - 1; i >= 0; i-- {
			m := completed[i]
			_ = dirFS.Rename(m.dst, m.src)
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			_ = dirFS.Remove(createdDirs[i])
		}
	}

	if len(ops) > 0 {
		if err := mkdirAllTrackedFS(dirFS, dirOf, newPath, 0o700, &createdDirs); err != nil {
			rollback()
			return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: create target %q: %w", newPath, err)
		}
	}

	moved := make([]string, 0, len(ops)+len(dedupeOps))
	for _, op := range ops {
		if err := mkdirAllTrackedFS(dirFS, dirOf, dirOf(op.dst), 0o700, &createdDirs); err != nil {
			rollback()
			return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: prepare parent for %q: %w", op.rel, err)
		}
		if err := dirFS.Rename(op.src, op.dst); err != nil {
			rollback()
			return ProjectMigrationResult{}, fmt.Errorf("migrate project dir: move %q: %w", op.rel, err)
		}
		completed = append(completed, op)
		moved = append(moved, op.rel)
	}
	for _, op := range dedupeOps {
		moved = append(moved, op.rel)
	}
	sort.Strings(moved)

	for _, op := range dedupeOps {
		_ = dirFS.Remove(op.src)
	}
	removeEmptyDirsBottomUp(mergedSrcDirs, dirFS.Remove)
	_ = dirFS.Remove(oldPath)

	return ProjectMigrationResult{
		OldDir:  oldPath,
		NewDir:  newPath,
		Moved:   moved,
		Changed: true,
	}, nil
}

func collectProjectCandidates(oldName string, readDir func() ([]fs.DirEntry, error), exists func(string) bool) ([]string, error) {
	if oldName == SagittariusDir {
		entries, err := readDir()
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), projectTempPrefix) {
				continue
			}
			out = append(out, e.Name())
		}
		sort.Strings(out)
		return out, nil
	}

	var out []string
	for _, name := range canonicalProjectEntries {
		if exists(name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

func planFSMoves(dirFS ProjectDirFS, join func(string, string) string, oldPath, newPath string, candidates []string, ops, dedupeOps *[]moveOp, mergedSrcDirs, conflicts *[]string) error {
	for _, rel := range candidates {
		if err := planFSMoveOne(dirFS, join, oldPath, newPath, rel, ops, dedupeOps, mergedSrcDirs, conflicts); err != nil {
			return err
		}
	}
	return nil
}

func planFSMoveOne(dirFS ProjectDirFS, join func(string, string) string, oldPath, newPath, rel string, ops, dedupeOps *[]moveOp, mergedSrcDirs, conflicts *[]string) error {
	src := join(oldPath, rel)
	dst := join(newPath, rel)

	srcInfo, err := dirFS.Stat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat source %q: %w", rel, err)
	}
	dstInfo, err := dirFS.Stat(dst)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			*ops = append(*ops, moveOp{
				rel:   rel,
				src:   src,
				dst:   dst,
				isDir: srcInfo.IsDir(),
			})
			return nil
		}
		return fmt.Errorf("stat destination %q: %w", rel, err)
	}

	if srcInfo.IsDir() && dstInfo.IsDir() {
		*mergedSrcDirs = append(*mergedSrcDirs, src)
		entries, readErr := dirFS.ReadDir(src)
		if readErr != nil {
			return fmt.Errorf("read source dir %q: %w", rel, readErr)
		}
		for _, e := range entries {
			if err := planFSMoveOne(dirFS, join, oldPath, newPath, path.Join(rel, e.Name()), ops, dedupeOps, mergedSrcDirs, conflicts); err != nil {
				return err
			}
		}
		return nil
	}
	if srcInfo.Mode().IsRegular() && dstInfo.Mode().IsRegular() {
		srcData, errS := dirFS.ReadFile(src)
		if errS != nil {
			return fmt.Errorf("read source %q: %w", rel, errS)
		}
		dstData, errD := dirFS.ReadFile(dst)
		if errD != nil {
			return fmt.Errorf("read destination %q: %w", rel, errD)
		}
		if bytes.Equal(srcData, dstData) {
			*dedupeOps = append(*dedupeOps, moveOp{
				rel:    rel,
				src:    src,
				dst:    dst,
				dedupe: true,
			})
			return nil
		}
	}
	*conflicts = append(*conflicts, rel)
	return nil
}

func mkdirAllTrackedFS(dirFS ProjectDirFS, dirOf func(string) string, target string, perm fs.FileMode, created *[]string) error {
	var missing []string
	cur := target
	for cur != "" {
		if _, err := dirFS.Stat(cur); err == nil {
			break
		}
		missing = append(missing, cur)
		parent := dirOf(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := dirFS.MkdirAll(missing[i], perm); err != nil {
			return err
		}
		*created = append(*created, missing[i])
	}
	return nil
}

func projectJoinFunc(workDir string) func(base, rel string) string {
	if strings.HasPrefix(workDir, "/") {
		return func(base, rel string) string { return path.Join(base, rel) }
	}
	return func(base, rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
}

func projectDirFunc(workDir string) func(string) string {
	if strings.HasPrefix(workDir, "/") {
		return path.Dir
	}
	return filepath.Dir
}
