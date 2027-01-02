package agents

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// ReloadSummary reports agent discovery results from /agents reload.
type ReloadSummary struct {
	TotalLoaded int
	LocalCount  int
	RemoteCount int
	NewAgents   []string
	Errors      []string
}

// Registry discovers local agent definitions (execution deferred to Phase 13+).
type Registry struct {
	mu         sync.RWMutex
	workDir    string
	projectDir string
	projectFS  FS
	trusted    bool
	agents     []Definition
	previous   map[string]struct{}
}

// ProjectAgentsDirFor returns <workDir>/<projectDir>/agents, defaulting a
// blank projectDir to config.SagittariusDir (".sagittarius").
func ProjectAgentsDirFor(workDir, projectDir string) string {
	return filepath.Join(config.ProjectSagittariusDirFor(workDir, projectDir), "agents")
}

// NewRegistry constructs an agent registry for workDir.
func NewRegistry(workDir string, trusted bool) *Registry {
	return NewRegistryWithFS(workDir, trusted, nil)
}

// NewRegistryWithFS constructs an agent registry whose workspace-local agent
// definitions are read via projectFS (defaulting to the local OS when nil).
func NewRegistryWithFS(workDir string, trusted bool, projectFS FS) *Registry {
	if projectFS == nil {
		projectFS = osFS{}
	}
	return &Registry{
		workDir:    workDir,
		projectDir: config.SagittariusDir,
		projectFS:  projectFS,
		trusted:    trusted,
		previous:   make(map[string]struct{}),
	}
}

// SetProjectDirName configures the workspace-local project directory name (for
// example ".agent") scanned by Reload for project-scoped agent definitions. A
// blank name resets to config.SagittariusDir (".sagittarius").
func (r *Registry) SetProjectDirName(name string) {
	if r == nil {
		return
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		trimmed = config.SagittariusDir
	}
	r.mu.Lock()
	r.projectDir = trimmed
	r.mu.Unlock()
}

// Reload rescans user and project agent directories plus extension agents.
func (r *Registry) Reload(ctx context.Context, extensionAgents []Definition) (ReloadSummary, error) {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()

	before := make(map[string]struct{}, len(r.agents))
	for _, a := range r.agents {
		before[a.Name] = struct{}{}
	}

	var collected []Definition
	var errors []string

	// Ascending precedence (last wins): extensions < user < project.
	collected = append(collected, extensionAgents...)
	if homeAgents, err := userAgentsDir(); err == nil {
		agents, loadErrs := LoadFromDirectory(homeAgents)
		collected = append(collected, agents...)
		for _, e := range loadErrs {
			errors = append(errors, e.Error())
		}
	}
	if r.trusted {
		projectAgents := ProjectAgentsDirFor(r.workDir, r.projectDir)
		agents, loadErrs := LoadFromDirectoryWithFS(projectAgents, r.projectFS)
		collected = append(collected, agents...)
		for _, e := range loadErrs {
			errors = append(errors, e.Error())
		}
	}

	byKey := make(map[string]Definition)
	for _, agent := range collected {
		key := strings.ToLower(strings.TrimSpace(agent.Name))
		if key == "" {
			continue
		}
		byKey[key] = agent
	}
	r.agents = make([]Definition, 0, len(byKey))
	for _, agent := range byKey {
		r.agents = append(r.agents, agent)
	}
	sort.Slice(r.agents, func(i, j int) bool {
		li := strings.ToLower(r.agents[i].Name)
		lj := strings.ToLower(r.agents[j].Name)
		if li != lj {
			return li < lj
		}
		return r.agents[i].Name < r.agents[j].Name
	})

	summary := ReloadSummary{
		TotalLoaded: len(r.agents),
		LocalCount:  len(r.agents),
		Errors:      errors,
	}
	for _, agent := range r.agents {
		if _, ok := before[agent.Name]; !ok {
			summary.NewAgents = append(summary.NewAgents, agent.Name)
		}
	}
	r.previous = before
	return summary, nil
}

// AllDefinitions returns discovered agent definitions.
func (r *Registry) AllDefinitions() []Definition {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Definition, len(r.agents))
	copy(out, r.agents)
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

func userAgentsDir() (string, error) {
	dir, err := config.ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agents"), nil
}

// FormatSummary renders a reload summary for slash output.
func FormatSummary(s ReloadSummary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Agents reloaded: %d total (%d local, %d remote)", s.TotalLoaded, s.LocalCount, s.RemoteCount)
	if len(s.NewAgents) > 0 {
		fmt.Fprintf(&b, "\nNew: %s", joinComma(s.NewAgents))
	}
	if len(s.Errors) > 0 {
		fmt.Fprintf(&b, "\nErrors: %d encountered during reload", len(s.Errors))
		for _, e := range s.Errors {
			b.WriteString("\n  - ")
			b.WriteString(e)
		}
	}
	return b.String()
}

func joinComma(items []string) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(items[0])
	for i := 1; i < len(items); i++ {
		b.WriteString(", ")
		b.WriteString(items[i])
	}
	return b.String()
}
