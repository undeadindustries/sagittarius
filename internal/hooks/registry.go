package hooks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// HookInfo describes a loaded hook for reporting / CLI listing.
type HookInfo struct {
	Event       HookEventName `json:"event"`
	Matcher     string        `json:"matcher"`
	Sequential  bool          `json:"sequential"`
	Name        string        `json:"name"`
	Command     string        `json:"command"`
	Source      ConfigSource  `json:"source"`
	Enabled     bool          `json:"enabled"`
	Trusted     bool          `json:"trusted"`
	Timeout     int           `json:"timeout"`
	Description string        `json:"description,omitempty"`
	RunsOn      string        `json:"runsOn,omitempty"`
}

// RegistryOptions configures a hook Registry with optional client vs host
// command executors and trust workspace key.
type RegistryOptions struct {
	GlobalHome   string
	ProjectRoot  string
	WorkspaceKey string
	PlansDir     string
	Env          []string
	ClientEnv    []string
	ClientExec   CommandExec
	HostExec     CommandExec
}

// Registry manages loaded hook definitions, trust status, and execution.
type Registry struct {
	globalHome    string
	projectRoot   string
	trustKey      string
	plansDir      string
	runner        *Runner
	trustMgr      *TrustManager
	globalEnabled bool
	disabledNames map[string]bool
	events        map[HookEventName][]HookDefinition
	mu            sync.RWMutex
}

// NewRegistry initializes an empty Registry.
func NewRegistry(globalHome, projectRoot, plansDir string) *Registry {
	return NewRegistryWithEnv(globalHome, projectRoot, plansDir, nil)
}

// NewRegistryWithEnv initializes an empty Registry whose hook subprocesses
// inherit env (or os.Environ() when env is nil).
func NewRegistryWithEnv(globalHome, projectRoot, plansDir string, env []string) *Registry {
	return NewRegistryWithOptions(RegistryOptions{
		GlobalHome:  globalHome,
		ProjectRoot: projectRoot,
		PlansDir:    plansDir,
		Env:         env,
	})
}

// NewRegistryWithOptions constructs a Registry with explicit client/host
// executors and workspace trust key.
func NewRegistryWithOptions(opts RegistryOptions) *Registry {
	trustKey := opts.WorkspaceKey
	if trustKey == "" {
		trustKey = opts.ProjectRoot
	}
	runner := NewRunnerWithEnv(opts.PlansDir, opts.Env)
	runner.ClientEnv = opts.ClientEnv
	runner.ClientExec = opts.ClientExec
	runner.HostExec = opts.HostExec
	return &Registry{
		globalHome:    opts.GlobalHome,
		projectRoot:   opts.ProjectRoot,
		trustKey:      trustKey,
		plansDir:      opts.PlansDir,
		runner:        runner,
		trustMgr:      NewTrustManager(opts.GlobalHome),
		globalEnabled: true,
		disabledNames: make(map[string]bool),
		events:        make(map[HookEventName][]HookDefinition),
	}
}

// TrustManager returns the underlying trust manager.
func (r *Registry) TrustManager() *TrustManager {
	return r.trustMgr
}

// SetPlansDir updates the plans directory exported as $GEMINI_PLANS_DIR to
// subsequent hooks (for example after a live paths.projectDir migration while
// running in fallback mode).
func (r *Registry) SetPlansDir(plansDir string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.plansDir = plansDir
	runner := r.runner
	r.mu.Unlock()
	if runner != nil {
		runner.SetPlansDir(plansDir)
	}
}

// LoadConfig builds hook definitions from global and project config documents.
func (r *Registry) LoadConfig(globalCfg, projectCfg *config.HooksConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.events = make(map[HookEventName][]HookDefinition)
	r.disabledNames = make(map[string]bool)
	r.globalEnabled = true

	// Check global enabled
	if globalCfg != nil && globalCfg.Enabled != nil {
		r.globalEnabled = *globalCfg.Enabled
	}
	// Project enabled wins if defined
	if projectCfg != nil && projectCfg.Enabled != nil {
		r.globalEnabled = *projectCfg.Enabled
	}

	// Collect disabled names
	if globalCfg != nil {
		for _, name := range globalCfg.Disabled {
			r.disabledNames[name] = true
		}
	}
	if projectCfg != nil {
		for _, name := range projectCfg.Disabled {
			r.disabledNames[name] = true
		}
	}

	// Helper to load event definitions
	addDefs := func(cfg *config.HooksConfig, source ConfigSource) {
		if cfg == nil || len(cfg.Events) == 0 {
			return
		}
		for evtStr, defs := range cfg.Events {
			evt := HookEventName(evtStr)
			for _, d := range defs {
				hookConfigs := make([]HookConfig, 0, len(d.Hooks))
				for _, h := range d.Hooks {
					hc := HookConfig{
						Type:        HookType(h.Type),
						Command:     h.Command,
						Name:        h.Name,
						Description: h.Description,
						Timeout:     h.Timeout,
						Source:      source,
						RunsOn:      h.RunsOn,
						Env:         h.Env,
					}
					if hc.Type == "" {
						hc.Type = TypeCommand
					}
					hookConfigs = append(hookConfigs, hc)
				}
				r.events[evt] = append(r.events[evt], HookDefinition{
					Matcher:    d.Matcher,
					Sequential: d.Sequential,
					Hooks:      hookConfigs,
				})
			}
		}
	}

	addDefs(globalCfg, SourceUser)
	addDefs(projectCfg, SourceProject)
}

// IsGlobalEnabled reports whether lifecycle hooks are globally enabled.
func (r *Registry) IsGlobalEnabled() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.globalEnabled
}

// FireEvent runs all matching trusted enabled hooks for an event.
func (r *Registry) FireEvent(ctx context.Context, event HookEventName, target string, input HookInput) ([]ExecutionResult, error) {
	r.mu.RLock()
	if !r.globalEnabled {
		r.mu.RUnlock()
		return nil, nil
	}
	defs := r.events[event]
	trustKey := r.trustKey
	disabledMap := make(map[string]bool, len(r.disabledNames))
	for k, v := range r.disabledNames {
		disabledMap[k] = v
	}
	r.mu.RUnlock()

	if len(defs) == 0 {
		return nil, nil
	}

	var allResults []ExecutionResult

	for _, def := range defs {
		if !Match(event, def.Matcher, target) {
			continue
		}

		// Filter active hooks in this definition
		var activeHooks []HookConfig
		for _, h := range def.Hooks {
			if disabledMap[h.Key()] {
				continue
			}
			if !r.trustMgr.IsTrusted(trustKey, h) {
				// Untrusted project hook skipped
				allResults = append(allResults, ExecutionResult{
					HookConfig: h,
					EventName:  event,
					Success:    false,
					Error:      fmt.Errorf("untrusted project hook %q skipped; run /hooks trust %s to approve it", h.Key(), h.Key()),
				})
				continue
			}
			activeHooks = append(activeHooks, h)
		}

		if len(activeHooks) == 0 {
			continue
		}

		var groupResults []ExecutionResult
		if def.Sequential {
			groupResults = r.runner.ExecuteHooksSequential(ctx, activeHooks, event, input)
		} else {
			groupResults = r.runner.ExecuteHooksParallel(ctx, activeHooks, event, input)
		}

		allResults = append(allResults, groupResults...)

		// Check if any hook stopped execution via continue=false or decision=deny/block
		for _, res := range groupResults {
			if res.Output != nil && (res.Output.IsBlocking() || res.Output.ShouldStop()) {
				return allResults, nil
			}
		}
	}

	return allResults, nil
}

// ListHooks returns a deterministic list of all configured hooks sorted by
// event name. HookInfo.Enabled reports per-hook enablement independent of
// IsGlobalEnabled so callers can distinguish individual toggles from a global
// pause.
func (r *Registry) ListHooks() []HookInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()

	events := r.sortedEventsLocked()
	var list []HookInfo
	for _, evt := range events {
		for _, d := range r.events[evt] {
			for _, h := range d.Hooks {
				enabled := !r.disabledNames[h.Key()]
				trusted := r.trustMgr.IsTrusted(r.trustKey, h)
				list = append(list, HookInfo{
					Event:       evt,
					Matcher:     d.Matcher,
					Sequential:  d.Sequential,
					Name:        h.Name,
					Command:     h.Command,
					Source:      h.Source,
					Enabled:     enabled,
					Trusted:     trusted,
					Timeout:     h.Timeout,
					Description: h.Description,
					RunsOn:      h.EffectiveRunsOn(),
				})
			}
		}
	}
	return list
}

func (r *Registry) sortedEventsLocked() []HookEventName {
	events := make([]HookEventName, 0, len(r.events))
	for evt := range r.events {
		events = append(events, evt)
	}
	slices.Sort(events)
	return events
}

// SetEnabled toggles global hooks execution.
func (r *Registry) SetEnabled(enabled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.globalEnabled = enabled
}

// IsEnabled returns whether hooks are globally enabled.
func (r *Registry) IsEnabled() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.globalEnabled
}

// DisableHook disables a specific hook by name or command key.
func (r *Registry) DisableHook(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disabledNames[key] = true
}

// EnableHook re-enables a specific hook by name or command key.
func (r *Registry) EnableHook(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.disabledNames, key)
}

// ErrUntrustedHook reports that a project hook has not been approved in the
// trust store and therefore must not execute, even as a manual test.
var ErrUntrustedHook = errors.New("untrusted project hook")

// ExecuteTestHook executes a specific hook by name or command key for testing.
// A test run executes the hook's command exactly like FireEvent does, so it
// applies the same trust gate: a project hook cloned in with a repository must
// be approved before it can run, otherwise "test" would be a one-click bypass
// of the trust prompt. Disabled hooks may still be tested so a user can check
// one before re-enabling it.
func (r *Registry) ExecuteTestHook(ctx context.Context, key string, input HookInput) (ExecutionResult, error) {
	return r.ExecuteTestHookMatch(ctx, key, "", "", "", input)
}

// ExecuteTestHookMatch executes a specific hook disambiguated by optional
// event, source, and command filters so colliding global/project hook names
// test the exact selected row.
func (r *Registry) ExecuteTestHookMatch(ctx context.Context, key, event, source, command string, input HookInput) (ExecutionResult, error) {
	h, evt, trustKey, ok := r.findHookMatch(key, event, source, command, false)
	if !ok {
		return ExecutionResult{}, fmt.Errorf("hook %q not found", key)
	}
	if !r.trustMgr.IsTrusted(trustKey, h) {
		return ExecutionResult{}, fmt.Errorf("%w %q: trust this project hook first (/hooks trust %s)", ErrUntrustedHook, h.Key(), h.Key())
	}
	return r.runner.ExecuteHook(ctx, h, evt, input), nil
}

type matchedHook struct {
	hook  HookConfig
	event HookEventName
}

func (r *Registry) findHookMatch(key, event, source, command string, preferUntrustedProject bool) (HookConfig, HookEventName, string, bool) {
	key = strings.TrimSpace(key)
	event = strings.TrimSpace(event)
	source = strings.TrimSpace(source)
	command = strings.TrimSpace(command)

	r.mu.RLock()
	defer r.mu.RUnlock()

	trustKey := r.trustKey
	var matches []matchedHook
	for _, evt := range r.sortedEventsLocked() {
		if event != "" && string(evt) != event {
			continue
		}
		for _, d := range r.events[evt] {
			for _, h := range d.Hooks {
				if source != "" && string(h.Source) != source {
					continue
				}
				if command != "" && h.Command != command {
					continue
				}
				if key != "" && h.Key() != key && h.Name != key && h.Command != key {
					continue
				}
				matches = append(matches, matchedHook{hook: h, event: evt})
			}
		}
	}
	if len(matches) == 0 {
		return HookConfig{}, "", trustKey, false
	}
	if preferUntrustedProject {
		for _, m := range matches {
			if m.hook.Source == SourceProject && !r.trustMgr.IsTrusted(trustKey, m.hook) {
				return m.hook, m.event, trustKey, true
			}
		}
		for _, m := range matches {
			if m.hook.Source == SourceProject {
				return m.hook, m.event, trustKey, true
			}
		}
	}
	return matches[0].hook, matches[0].event, trustKey, true
}

// TrustNamed records the named hook in the trust store. When both a global and
// project hook share a name, TrustNamed prefers the untrusted project hook so
// approving a project hook is never shadowed by a same-named global hook.
func (r *Registry) TrustNamed(name string) error {
	return r.TrustHookMatch(name, "", "", "")
}

// TrustHookMatch records a hook matching name and optional event, source, and
// command filters in the trust store. Global hooks are already trusted and
// trusting one is a no-op.
func (r *Registry) TrustHookMatch(name, event, source, command string) error {
	h, _, trustKey, ok := r.findHookMatch(name, event, source, command, true)
	if !ok {
		return fmt.Errorf("hook %q not found", name)
	}
	return r.trustMgr.TrustHook(trustKey, h)
}

// TrustAll records every loaded project hook in the trust store.
func (r *Registry) TrustAll() error {
	r.mu.RLock()
	root := r.trustKey
	var list []HookConfig
	for _, defs := range r.events {
		for _, d := range defs {
			list = append(list, d.Hooks...)
		}
	}
	r.mu.RUnlock()
	for _, h := range list {
		if err := r.trustMgr.TrustHook(root, h); err != nil {
			return err
		}
	}
	return nil
}
