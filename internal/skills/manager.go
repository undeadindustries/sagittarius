package skills

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// errSkillsDisabled is returned by Content when the global skills toggle is off.
var errSkillsDisabled = errors.New("skills are turned off (set sagittarius.skillsEnabled to true in /settings)")

// Manager discovers skills and tracks session-active skill names.
type Manager struct {
	mu              sync.RWMutex
	skills          []Definition
	active          map[string]struct{}
	workDir         string
	projectDir      string
	projectFS       FS
	syncer          func(skill Definition, dir string) (string, error)
	trusted         bool
	enabled         bool
	skipUserSkills  bool
	extensionSkills []Definition
}

// NewManager constructs a skill manager for workDir with skills enabled by default.
func NewManager(workDir string, trusted bool) *Manager {
	return NewManagerWithFS(workDir, trusted, nil)
}

// NewManagerWithFS constructs a skill manager whose workspace-local skills are
// read via projectFS (falling back to the local OS when nil), while user/global
// skills continue to load from the client's local filesystem.
func NewManagerWithFS(workDir string, trusted bool, projectFS FS) *Manager {
	if projectFS == nil {
		projectFS = osFS{}
	}
	return &Manager{
		workDir:    workDir,
		projectDir: config.SagittariusDir,
		projectFS:  projectFS,
		trusted:    trusted,
		enabled:    true,
		active:     make(map[string]struct{}),
	}
}

// SetProjectDirName configures the workspace-local project directory name (for
// example ".agent") scanned by Discover for project-scoped skills. A blank
// name resets to config.SagittariusDir (".sagittarius").
func (m *Manager) SetProjectDirName(name string) {
	if m == nil {
		return
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		trimmed = config.SagittariusDir
	}
	m.mu.Lock()
	m.projectDir = trimmed
	m.mu.Unlock()
}

// SetSyncer installs an optional callback invoked on ActivateContent / Content
// for non-project skills (such as syncing client-global skill scripts to a
// remote host cache and returning the remote directory path).
func (m *Manager) SetSyncer(fn func(skill Definition, dir string) (string, error)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.syncer = fn
	m.mu.Unlock()
}

// SetEnabled toggles whether the manager exposes any discovered skills.
// Discovery keeps the underlying slice populated so re-enabling mid-session
// restores skills immediately without another disk scan.
func (m *Manager) SetEnabled(enabled bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = enabled
}

// SetSkipUserSkills controls whether Discover skips user-global skill
// directories (~/.sagittarius/skills and ~/.agents/skills) and scans only
// workspace-local skills. Used by --isolated clean-room benchmark runs.
func (m *Manager) SetSkipUserSkills(skip bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skipUserSkills = skip
}

// Enabled reports whether skills are currently enabled on this manager.
func (m *Manager) Enabled() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabled
}

// Discover rescans skill directories with fork precedence:
// extensions (lowest) → user → user .agents → workspace → workspace .agents.
func (m *Manager) Discover(ctx context.Context, extensionSkills []Definition) error {
	_ = ctx
	m.mu.Lock()
	defer m.mu.Unlock()

	m.extensionSkills = append([]Definition(nil), extensionSkills...)
	ordered := make([][]Definition, 0, 5)

	if len(extensionSkills) > 0 {
		ordered = append(ordered, extensionSkills)
	}
	if !m.skipUserSkills {
		userDir, userDirErr := UserSkillsDir()
		if userDirErr == nil {
			if skills, err := LoadFromDir(userDir); err == nil {
				ordered = append(ordered, skills)
			} else {
				slog.Warn("user skills discovery failed", "error", err)
			}
		}
		if agentDir, err := UserAgentSkillsDir(); err == nil && (userDirErr != nil || !sameSkillsDir(userDir, agentDir, osFS{})) {
			if skills, err := LoadFromDir(agentDir); err == nil {
				ordered = append(ordered, skills)
			} else {
				slog.Warn("user agent skills discovery failed", "error", err)
			}
		}
	}
	if m.trusted {
		projSkillsDir := ProjectSkillsDirFor(m.workDir, m.projectDir)
		if skills, err := LoadFromDirWithFS(projSkillsDir, m.projectFS); err == nil {
			markProjectScoped(skills)
			ordered = append(ordered, skills)
		} else {
			slog.Warn("project skills discovery failed", "error", err)
		}
		agentSkillsDir := ProjectAgentSkillsDir(m.workDir)
		if !sameSkillsDir(projSkillsDir, agentSkillsDir, m.projectFS) {
			if skills, err := LoadFromDirWithFS(agentSkillsDir, m.projectFS); err == nil {
				markProjectScoped(skills)
				ordered = append(ordered, skills)
			} else {
				slog.Warn("project agent skills discovery failed", "error", err)
			}
		}
	}

	byName := make(map[string]Definition)
	for _, batch := range ordered {
		for _, skill := range batch {
			if existing, ok := byName[skill.Name]; ok && existing.Location != skill.Location {
				slog.Warn("skill name conflict", "name", skill.Name, "overriding", skill.Location, "previous", existing.Location)
			}
			byName[skill.Name] = skill
		}
	}
	m.skills = make([]Definition, 0, len(byName))
	for _, skill := range byName {
		m.skills = append(m.skills, skill)
	}
	sort.Slice(m.skills, func(i, j int) bool {
		return m.skills[i].Name < m.skills[j].Name
	})
	return nil
}

// Skills returns enabled discovered skills, or nil when skills are globally disabled.
func (m *Manager) Skills() []Definition {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.enabled {
		return nil
	}
	out := make([]Definition, 0, len(m.skills))
	for _, s := range m.skills {
		if !s.Disabled {
			out = append(out, s)
		}
	}
	return out
}

// AllSkills returns all discovered skills including disabled ones.
func (m *Manager) AllSkills() []Definition {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Definition, len(m.skills))
	copy(out, m.skills)
	return out
}

// Get returns a skill by name (case-insensitive), or nil when skills are disabled.
func (m *Manager) Get(name string) *Definition {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.enabled {
		return nil
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	for i := range m.skills {
		if strings.ToLower(m.skills[i].Name) == lower {
			s := m.skills[i]
			return &s
		}
	}
	return nil
}

// Activate marks a skill as active for the session.
func (m *Manager) Activate(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active[name] = struct{}{}
}

// IsActive reports whether a skill is active in the session.
func (m *Manager) IsActive(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.active[name]
	return ok
}

// Reset clears session-scoped active skill names.
func (m *Manager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active = make(map[string]struct{})
}

// maxSuggestions caps how many near matches a not-found error lists. A user
// can easily have a hundred skills installed, so dumping every name produces an
// error message no one can read.
const maxSuggestions = 5

// Content returns XML-wrapped skill instructions for the model without marking
// the skill active. Callers that want the skill remembered for the session use
// ActivateContent instead.
func (m *Manager) Content(name string) (string, error) {
	if !m.Enabled() {
		return "", errSkillsDisabled
	}
	skill := m.Get(name)
	if skill == nil {
		return "", m.notFoundError(name)
	}
	dir := skillDir(skill.Location)
	var fsys FS = osFS{}
	if skill.ProjectScoped && m.projectFS != nil {
		fsys = m.projectFS
	}
	resources, _ := folderListingWithFS(dir, fsys)
	body := skill.Body
	m.mu.RLock()
	syncer := m.syncer
	m.mu.RUnlock()
	if !skill.ProjectScoped && syncer != nil {
		syncedDir, syncErr := syncer(*skill, dir)
		if syncErr != nil {
			slog.Warn("remote skill sync failed", slog.String("skill", skill.Name), slog.Any("error", syncErr))
			resources = strings.TrimRight(resources, "\n") +
				fmt.Sprintf("\n  [remote_skill_sync_warning: failed to sync skill files to remote host (%v); local paths above are not accessible on the remote host]", syncErr)
		} else if syncedDir != "" {
			body = rewriteRemoteSkillBody(body, dir, syncedDir)
			if dir != "" {
				resources = strings.ReplaceAll(resources, dir, syncedDir)
			}
			resources = strings.TrimRight(resources, "\n") + fmt.Sprintf("\n  [remote_skill_dir: %s]", syncedDir)
		}
	}
	return fmt.Sprintf(`<activated_skill name="%s">
  <instructions>
    %s
  </instructions>

  <available_resources>
    %s
  </available_resources>
</activated_skill>`, skill.Name, body, resources), nil
}

// relSkillResourceRe matches relative skill resource references like
// scripts/run.sh, ./scripts/run.sh, references/foo.md, or assets/icon.png
// preceded by start-of-line or common delimiter characters (never a slash or
// URL scheme character).
var relSkillResourceRe = regexp.MustCompile(`(^|[\s"'` + "`" + `(\[])(?:\./)?((?:scripts|references|assets)/[^\s"'` + "`" + `)\]]+)`)

// rewriteRemoteSkillBody rewrites client-local skill directory paths and
// relative scripts/references/assets references in a skill body to the
// remote syncedDir so shell commands executed on the remote host resolve them.
func rewriteRemoteSkillBody(body, localDir, remoteDir string) string {
	out := body
	if localDir != "" && remoteDir != "" {
		out = strings.ReplaceAll(out, localDir, remoteDir)
	}
	if remoteDir == "" {
		return out
	}
	return relSkillResourceRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := relSkillResourceRe.FindStringSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		return sub[1] + path.Join(remoteDir, sub[2])
	})
}

// ActivateContent returns XML-wrapped skill instructions for the model and
// marks the skill active for the session.
func (m *Manager) ActivateContent(name string) (string, error) {
	content, err := m.Content(name)
	if err != nil {
		return "", err
	}
	m.Activate(name)
	return content, nil
}

// notFoundError reports an unknown skill name alongside its nearest matches.
func (m *Manager) notFoundError(name string) error {
	near := m.nearestNames(name)
	if len(near) == 0 {
		return fmt.Errorf("unknown skill %q (see /skills for the installed list)", name)
	}
	return fmt.Errorf("unknown skill %q; did you mean: %s (see /skills for the full list)", name, strings.Join(near, ", "))
}

// nearestNames returns up to maxSuggestions enabled skill names related to
// name: prefix matches first, then substring matches, each alphabetically.
func (m *Manager) nearestNames(name string) []string {
	lower := strings.ToLower(strings.TrimSpace(name))
	var prefix, contains []string
	for _, s := range m.Skills() {
		ls := strings.ToLower(s.Name)
		switch {
		case lower == "":
			prefix = append(prefix, s.Name)
		case strings.HasPrefix(ls, lower):
			prefix = append(prefix, s.Name)
		case strings.Contains(ls, lower):
			contains = append(contains, s.Name)
		}
	}
	out := append(prefix, contains...)
	if len(out) > maxSuggestions {
		out = out[:maxSuggestions]
	}
	return out
}

func skillDir(location string) string {
	// SKILL.md lives in the skill directory root or a subdirectory.
	dir := location
	if strings.HasSuffix(strings.ToLower(location), "skill.md") {
		dir = location[:len(location)-len("SKILL.md")]
	}
	return strings.TrimRight(dir, "/\\")
}

func markProjectScoped(defs []Definition) {
	for i := range defs {
		defs[i].ProjectScoped = true
	}
}

// sameSkillsDir reports whether a and b resolve to the same skills directory,
// avoiding duplicate discovery and spurious conflict logs when projectDir is
// ".agents" (or globalDir is "~/.agents").
func sameSkillsDir(a, b string, fsys FS) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == cb {
		return true
	}
	if fsys != nil {
		ai, errA := fsys.Stat(ca)
		bi, errB := fsys.Stat(cb)
		if errA == nil && errB == nil && os.SameFile(ai, bi) {
			return true
		}
	}
	return false
}

func folderListingWithFS(dir string, fsys FS) (string, error) {
	if fsys == nil {
		fsys = osFS{}
	}
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "(empty)", nil
	}
	var b strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&b, "  %s\n", entry.Name())
	}
	return b.String(), nil
}
