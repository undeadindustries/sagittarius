package agent

import (
	"strings"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// SetGenerator replaces the content generator (used after provider changes)
// and clears any recorded provider-unavailable error.
func (r *Runner) SetGenerator(gen provider.ContentGenerator) {
	r.genMu.Lock()
	prev := r.gen
	r.gen = gen
	r.genErr = nil
	r.genMu.Unlock()
	if prev != nil && prev != gen {
		if chain, ok := prev.(interface{ ResetResponseChain() }); ok {
			chain.ResetResponseChain()
		}
	}
	if gen != nil && gen != prev {
		if chain, ok := gen.(interface{ ResetResponseChain() }); ok {
			chain.ResetResponseChain()
		}
	}
}

// SetModel updates the model used for generate requests directly.
func (r *Runner) SetModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	r.prefixDet.noteExpectedBreak("model-change")
	r.modelMu.Lock()
	changed := r.model != model
	r.model = model
	r.modelMu.Unlock()
	if changed {
		r.resetResponseChain()
	}
}

// PinModel locks the runner to an explicit model, bypassing mode routing.
func (r *Runner) PinModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	r.modelMu.Lock()
	r.modelPinned = true
	r.modelMu.Unlock()
	r.SetModel(model)
}

// SetRegistry replaces the tool registry and rebuilds the scheduler. Safe to
// call from a slash-command handler while a turn streams on another goroutine.
func (r *Runner) SetRegistry(registry *tools.Registry) {
	if registry == nil {
		return
	}

	registerGoalTools(r, registry)
	registerGrillTools(r, registry)
	registerPlanTools(r, registry)
	registerTeamTools(r, registry)
	registerSubagentTools(r, registry, r.settingsSnapshot())
	registerWorkingMemoryTools(r, registry, r.settingsSnapshot())
	registerWaitUntilTool(r, registry)
	if !r.isolated {
		registry.Register(newSaveMemoryTool(r))
	}

	r.regMu.Lock()
	r.mergeSchedulerGrantsLocked()
	scheduler := tools.NewScheduler(
		registry,
		approvalToPolicy(r.ApprovalMode()),
		r.interactive,
		r.InteractionMode,
		r.workspace,
		r.schedulerOptions()...,
	)
	r.registry = registry
	r.scheduler = scheduler
	r.regMu.Unlock()

	// The base prompt's tool-derived flags (SymbolsEnabled, the available-tools
	// list) are computed from the registered tools, so a registry swap can make
	// them stale — e.g. NewRunner builds the prompt against a default registry
	// that always includes find_symbol, then main.go swaps in the real registry
	// which may exclude it when sagittarius.symbols.enabled is false. Recompose
	// the system prompt off the registry lock so it reflects the new registry.
	r.prefixDet.noteExpectedBreak("tools-change")
	r.rebuildSystem()
}

// Registry returns the active tool registry.
func (r *Runner) Registry() *tools.Registry {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	return r.registry
}

// ReloadSystemInstruction re-reads AGENTS.md memory and the selected custom
// prompt file, then recomposes the system prompt (personality or custom prompt
// + memory + mode suffix).
func (r *Runner) ReloadSystemInstruction() error {
	var memory string
	var files []string
	var err error
	if r.isolated {
		memory, files, err = DiscoverIsolatedSystemInstructionAndFilesWithHost(r.workDir, r.hostOrLocal())
	} else {
		memory, files, err = DiscoverSystemInstructionAndFilesWithHostAndDir(r.workDir, r.ProjectDirName(), r.hostOrLocal())
	}
	if err != nil {
		return err
	}
	r.prefixDet.noteExpectedBreak("memory-reload")
	r.modelMu.Lock()
	r.memory = memory
	r.loadedMemoryFiles = files
	r.systemDirty = false
	r.customPromptCached = false
	r.modelMu.Unlock()
	r.rebuildSystem()
	return nil
}
